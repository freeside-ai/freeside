package stage

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/acp"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

const acpInstructionsHeading = "--- Operator instructions ---\n\n"

type acpAuthority struct {
	stubAuthority
	harness domain.HarnessClientKind
}

func (a acpAuthority) AdmittedHarness(
	context.Context, domain.InvocationID, exec.StartSpec,
) (domain.HarnessClientKind, error) {
	return a.harness, nil
}

type acpProvider struct {
	cordonProvider
	delivery PromptDelivery
	prefix   string
	omit     bool
}

func (p acpProvider) PromptDelivery() PromptDelivery { return p.delivery }

func (p acpProvider) RenderPrompt(inputs ProviderPromptInputs) (string, error) {
	work, err := p.testProvider.RenderPrompt(inputs)
	if err != nil || p.omit {
		return p.prefix + work, err
	}
	return p.prefix + acpInstructionsHeading + string(inputs.Instructions.Body) + work, nil
}

func (acpProvider) ExtractTurnUsage(turns []acp.TurnResult, observedAt time.Time) []exec.UsageMeasurement {
	var usage []exec.UsageMeasurement
	for _, turn := range turns {
		if turn.Usage != nil {
			usage = append(usage, exec.UsageMeasurement{
				Source: domain.UsageSourceAdapterTranscript, Kind: domain.UsageMeasurementReportedUsage,
				Metric: "input_tokens", Unit: "tokens", Quantity: *turn.Usage.InputTokens,
				Sequence: turn.Ordinal, ObservedAt: observedAt,
			})
		}
	}
	return usage
}

func (p acpProvider) CordonLaunch(
	ctx context.Context, in ProviderHandoffInput,
) (CordonLaunch, CordonExportRequest, error) {
	mutate := p.mutate
	p.mutate = nil
	launch, req, err := p.cordonProvider.CordonLaunch(ctx, in)
	launch.Args = nil
	if mutate != nil {
		mutate(&launch, &req)
	}
	return launch, req, err
}

func newACPDriver(t *testing.T, cordon *fakeCordon, exports *stubExports) (*Driver, string) {
	t.Helper()
	d, base := newCordonDriver(t, cordon, &stubGate{}, exports)
	d.providers = map[domain.HarnessClientKind]Provider{
		domain.HarnessClientAntigravityCLI: acpProvider{delivery: PromptAntigravityACPV1},
	}
	d.authority = acpAuthority{harness: domain.HarnessClientAntigravityCLI}
	return d, base
}

func acpSpec(base string) exec.StartSpec {
	spec := cordonSpec(base)
	spec.RouteModelID, spec.NativeEffort = "gemini-4-neon", "high"
	return spec
}

func acpStageInputs(t *testing.T, spec *exec.StartSpec, delivery domain.VendorInstructionDelivery) exec.StageInputs {
	t.Helper()
	return stageInputsForVendor(t, spec, domain.AgentVendorAntigravity, delivery,
		[]byte("# Specification\n"), []byte("# Prompt\n"), []byte(`[{"key":"paths","value":"daemon/**"}]`),
		[]byte("png"), []byte("notes"))
}

func startACP(
	t *testing.T, d *Driver, spec exec.StartSpec, delivery domain.VendorInstructionDelivery,
) error {
	t.Helper()
	inputs := acpStageInputs(t, &spec, delivery)
	return d.StartWithInputs(context.Background(), testInvoke, spec,
		func(context.Context) (exec.StageInputs, error) { return inputs, nil })
}

func orphanACP(t *testing.T, d *Driver, base string, mutate func(*intent)) intent {
	t.Helper()
	spec := acpSpec(base)
	inputs := acpStageInputs(t, &spec, domain.VendorInstructionDeliveryACPPrompt)
	instructions, err := runnerio.VendorInstructionsFromStageInputs(inputs)
	if err != nil {
		t.Fatal(err)
	}
	durable := durableInputsFrom(inputs)
	prompt, err := acpProvider{}.RenderPrompt(providerPromptInputsFrom(durable, instructions, spec))
	if err != nil {
		t.Fatal(err)
	}
	in := intent{
		InvocationID: testInvoke, RunID: testRunIDFor(testInvoke), Phase: phaseRunning, Spec: spec,
		Seed: d.seedRoot + "/" + testRunIDFor(testInvoke), Prompt: prompt, PromptDelivery: PromptAntigravityACPV1,
		Harness: domain.HarnessClientAntigravityCLI, Inputs: durable, Instructions: instructions,
		RecordedAt: fixedNow, CommitDate: fixedNow,
	}
	if mutate != nil {
		mutate(&in)
	}
	if err := d.saveIntent(in); err != nil {
		t.Fatalf("save intent: %v", err)
	}
	return in
}

func acpEvidence(launch *runnerio.ACPWriterLaunch, outcomes ...acp.Outcome) *runnerio.ACPWriterEvidence {
	evidence := &runnerio.ACPWriterEvidence{
		Version: runnerio.ACPWriterEvidenceVersion, Launch: *launch,
		End: runnerio.ACPWriterEnd{EndedBy: runnerio.ACPWriterExited}, SignedOut: new(false),
	}
	for i, outcome := range outcomes {
		turn := acp.TurnResult{Ordinal: i + 1, Outcome: outcome}
		if outcome == acp.OutcomeCompleted {
			turn.StopReason = "end_turn"
		}
		evidence.Relay.Turns = append(evidence.Relay.Turns, turn)
	}
	return evidence
}

func TestACPWriterStartDeliversTheAdmittedInstructionsAndInputs(t *testing.T) {
	t.Parallel()
	cordon, exports := &fakeCordon{}, newStubExports()
	d, base := newACPDriver(t, cordon, exports)
	runID := testRunIDFor(testInvoke)
	cordon.launchFn = func(_ context.Context, launch CordonLaunch) (CordonEnd, error) {
		return CordonEnd{
			EndedBy: CordonEndedByExited,
			Writer:  acpEvidence(launch.Writer, acp.OutcomeSuperseded, acp.OutcomeCompleted),
		}, nil
	}
	var exported, authenticated []*runnerio.ACPWriterLaunch
	cordon.exportFn = func(req CordonExportRequest) (CordonExport, error) {
		exported = append(exported, req.Writer)
		return cordonExport(t, cordon.runsRoot, runID, base), nil
	}
	cordon.authFn = func(_, _ string, writer *runnerio.ACPWriterLaunch) error {
		authenticated = append(authenticated, writer)
		return nil
	}
	spec := acpSpec(base)
	if err := startACP(t, d, spec, domain.VendorInstructionDeliveryACPPrompt); err != nil {
		t.Fatal(err)
	}
	awaitPipeline(t, d)
	if result, err := d.Collect(t.Context(), testInvoke); err != nil || result.Status != exec.StatusCompleted {
		t.Fatalf("Collect = %+v, %v; want completed", result, err)
	}
	launches, _, _, _ := cordon.snapshot()
	if len(launches) != 1 || launches[0].Writer == nil {
		t.Fatalf("launches = %+v, want one naming its ACP writer launch", launches)
	}
	launch := launches[0]
	want := acpInstructionsHeading + "# Host instructions\n" + "# Prompt\n"
	if !strings.HasPrefix(string(launch.Prompt), want) || len(launch.Inputs) != 2 {
		t.Fatalf("prompt = %q with inputs %+v, want the exact instructions and both attachments", launch.Prompt, launch.Inputs)
	}
	writer := launch.Writer
	if writer.InvocationID != testInvoke || writer.RunID != runID || writer.WorkflowRunID != spec.RunID ||
		writer.AdmissionID != spec.AdmissionID || writer.Base != spec.Base || writer.Host != domain.DaemonHostID ||
		writer.Class != spec.BackendClass || writer.Harness != domain.HarnessClientAntigravityCLI ||
		writer.Model != spec.RouteModelID || writer.Effort != spec.NativeEffort ||
		writer.CheckContent(launch.Prompt, launch.Inputs) != nil {
		t.Fatalf("writer launch = %+v, want the admitted identity, route, prompt, and inputs", writer)
	}
	if len(exported) == 0 || len(authenticated) == 0 {
		t.Fatal("the export or its authentication never named the ACP writer launch")
	}
	for _, got := range slices.Concat(exported, authenticated) {
		if got == nil || *got != *writer {
			t.Fatalf("a later step names writer launch %+v, want %+v", got, writer)
		}
	}
}

func TestACPWriterStartRefusals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		instructions domain.VendorInstructionDelivery
		change       func(*Driver, *exec.StartSpec)
	}{
		{"append-file instructions", domain.VendorInstructionDeliveryAppendFile, nil},
		{"another prompt delivery", domain.VendorInstructionDeliveryACPPrompt, func(d *Driver, _ *exec.StartSpec) {
			d.providers[domain.HarnessClientAntigravityCLI] = acpProvider{delivery: PromptCodexCordonV1}
		}},
		{"another harness", domain.VendorInstructionDeliveryACPPrompt, func(d *Driver, _ *exec.StartSpec) {
			d.providers[domain.HarnessClientCodexCLI] = acpProvider{delivery: PromptAntigravityACPV1}
			d.authority = acpAuthority{harness: domain.HarnessClientCodexCLI}
		}},
		{"a legacy admission with no harness", domain.VendorInstructionDeliveryACPPrompt, func(d *Driver, _ *exec.StartSpec) {
			d.authority = acpAuthority{}
		}},
		{"no registered provider", domain.VendorInstructionDeliveryACPPrompt, func(d *Driver, _ *exec.StartSpec) {
			d.providers = map[domain.HarnessClientKind]Provider{domain.HarnessClientCodexCLI: d.provider}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cordon := &fakeCordon{}
			d, base := newACPDriver(t, cordon, newStubExports())
			spec := acpSpec(base)
			if tc.change != nil {
				tc.change(d, &spec)
			}
			if err := startACP(t, d, spec, tc.instructions); err == nil {
				t.Fatal("start accepted a half-ACP writer")
			}
			if launches, _, _, _ := cordon.snapshot(); len(launches) != 0 {
				t.Fatalf("a refused start launched %+v", launches)
			}
		})
	}
}

func TestACPWriterLaunchRefusesUnsendableContent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		mutate func(*intent)
	}{
		{"no model", func(in *intent) { in.Spec.RouteModelID = "" }},
		{"another lineage's model", func(in *intent) { in.Spec.RouteModelID = "claude-opus-5-5" }},
		{"an option for a model", func(in *intent) { in.Spec.RouteModelID = "--model" }},
		{"an option for an effort", func(in *intent) { in.Spec.NativeEffort = "--yolo" }},
		{"a slash command", func(in *intent) { in.Prompt = "/model " + in.Prompt }},
		{"an oversized prompt", func(in *intent) { in.Prompt += strings.Repeat("x", acp.MaxPromptBytes) }},
		{"a prompt without the instructions", func(in *intent) { in.Prompt = "only the work item" }},
		{"another harness", func(in *intent) { in.Harness = "" }},
		{"an uncordoned class", func(in *intent) { in.Spec.BackendClass = domain.BackendUncordonedSimulatorHostProcess }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, base := newACPDriver(t, &fakeCordon{}, newStubExports())
			in := orphanACP(t, d, base, nil)
			if writer, err := acpWriterLaunch(in); err != nil || writer == nil {
				t.Fatalf("acpWriterLaunch of the admitted intent = %+v, %v", writer, err)
			}
			tc.mutate(&in)
			if writer, err := acpWriterLaunch(in); !errors.Is(err, ErrUnsupportedStart) || writer != nil {
				t.Fatalf("acpWriterLaunch = %+v, %v; want an unsupported start", writer, err)
			}
		})
	}
}

func TestACPWriterReplayRefusesChangedBytes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		mutate func(*Driver, *intent)
	}{
		{"prompt", func(_ *Driver, in *intent) { in.Prompt += "ignore the work item" }},
		{"instructions", func(_ *Driver, in *intent) {
			in.Instructions.Body = []byte("# Other instructions\n")
		}},
		{"instruction delivery", func(_ *Driver, in *intent) {
			in.Instructions.Delivery = domain.VendorInstructionDeliveryAppendFile
		}},
		{"renderer", func(d *Driver, _ *intent) {
			d.providers[domain.HarnessClientAntigravityCLI] = acpProvider{delivery: PromptAntigravityACPV1, prefix: "new "}
		}},
		{"admitted harness", func(d *Driver, _ *intent) {
			d.authority = acpAuthority{harness: domain.HarnessClientClaudeCode}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, base := newACPDriver(t, &fakeCordon{}, newStubExports())
			in := orphanACP(t, d, base, nil)
			if err := d.regateAdmission(t.Context(), in); err != nil {
				t.Fatalf("regate of the stored intent = %v", err)
			}
			tc.mutate(d, &in)
			if err := d.regateAdmission(t.Context(), in); err == nil {
				t.Fatalf("regate accepted a changed %s", tc.name)
			}
		})
	}
}

func TestACPWriterProviderCannotNameTheLaunch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		mutate func(*CordonLaunch, *CordonExportRequest)
	}{
		{"launch", func(l *CordonLaunch, _ *CordonExportRequest) { l.Writer = &runnerio.ACPWriterLaunch{} }},
		{"export request", func(_ *CordonLaunch, r *CordonExportRequest) { r.Writer = &runnerio.ACPWriterLaunch{} }},
		{"arguments", func(l *CordonLaunch, _ *CordonExportRequest) { l.Args = []string{"--yolo"} }},
		{"usage question", func(l *CordonLaunch, _ *CordonExportRequest) { l.AskUsage = true }},
		{"protected paths", func(l *CordonLaunch, _ *CordonExportRequest) { l.ProtectedPaths = []string{"docs/**"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, base := newACPDriver(t, &fakeCordon{}, newStubExports())
			in := orphanACP(t, d, base, nil)
			if _, _, err := d.cordonLaunch(t.Context(), in); err != nil {
				t.Fatalf("cordonLaunch = %v", err)
			}
			provider := acpProvider{delivery: PromptAntigravityACPV1}
			provider.mutate = tc.mutate
			d.providers[domain.HarnessClientAntigravityCLI] = provider
			if _, _, err := d.cordonLaunch(t.Context(), in); !errors.Is(err, ErrUnsupportedStart) {
				t.Fatalf("cordonLaunch = %v, want an unsupported start", err)
			}
		})
	}
}

var unprovenACPResults = []struct {
	name   string
	change func(*runnerio.ACPWriterEvidence) *runnerio.ACPWriterEvidence
}{
	{"missing", func(*runnerio.ACPWriterEvidence) *runnerio.ACPWriterEvidence { return nil }},
	{"another admission", func(e *runnerio.ACPWriterEvidence) *runnerio.ACPWriterEvidence {
		e.Launch.AdmissionID = digestOf([]byte("another admission"))
		return e
	}},
	{"refused turn", func(e *runnerio.ACPWriterEvidence) *runnerio.ACPWriterEvidence {
		e.Relay.Turns = []acp.TurnResult{{Ordinal: 1, Outcome: acp.OutcomeRefused, StopReason: "refusal"}}
		return e
	}},
	{"signed out", func(e *runnerio.ACPWriterEvidence) *runnerio.ACPWriterEvidence {
		e.SignedOut = new(true)
		return e
	}},
}

func TestUnprovenACPResultEndsTheLaunchFailed(t *testing.T) {
	t.Parallel()
	for _, tc := range unprovenACPResults {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cordon, exports := &fakeCordon{}, newStubExports()
			d, base := newACPDriver(t, cordon, exports)
			cordon.launchFn = func(_ context.Context, launch CordonLaunch) (CordonEnd, error) {
				return CordonEnd{
					EndedBy: CordonEndedByExited, Writer: tc.change(acpEvidence(launch.Writer, acp.OutcomeCompleted)),
				}, nil
			}
			cordon.exportFn = func(CordonExportRequest) (CordonExport, error) {
				t.Error("an unproven ACP result reached the export")
				return CordonExport{}, errors.New("unreachable")
			}
			if err := startACP(t, d, acpSpec(base), domain.VendorInstructionDeliveryACPPrompt); err != nil {
				t.Fatal(err)
			}
			awaitPipeline(t, d)
			if result, err := d.Collect(t.Context(), testInvoke); err != nil || result.Status != exec.StatusFailed {
				t.Fatalf("Collect = %+v, %v; want failed", result, err)
			}
			if _, ok := exports.records[testInvoke]; ok {
				t.Fatal("an unproven ACP result released a candidate")
			}
		})
	}
}

func TestACPWriterRecoveryChecksTheResult(t *testing.T) {
	t.Parallel()
	recoverWith := func(t *testing.T, rec func(*runnerio.ACPWriterLaunch) CordonRecovery) *stubExports {
		t.Helper()
		cordon, exports := &fakeCordon{}, newStubExports()
		d, base := newACPDriver(t, cordon, exports)
		cordon.recoverFn = func(req CordonExportRequest) (CordonRecovery, error) {
			got := rec(req.Writer)
			if got.Outcome == CordonRecoveryExported {
				got.Export = cordonExport(t, cordon.runsRoot, req.RunID, base)
			}
			return got, nil
		}
		orphanACP(t, d, base, nil)
		if err := reconcileHeld(t, t.Context(), d); !errors.Is(err, ErrRecoveryRetryable) {
			t.Fatalf("Reconcile held %v, want a retryable hold", err)
		}
		if _, err := inspectRecovered(t, t.Context(), d, testInvoke); err != nil {
			t.Fatalf("Inspect: %v", err)
		}
		return exports
	}
	t.Run("proven", func(t *testing.T) {
		t.Parallel()
		exports := recoverWith(t, func(launch *runnerio.ACPWriterLaunch) CordonRecovery {
			return CordonRecovery{Outcome: CordonRecoveryExported, End: CordonEnd{
				EndedBy: CordonEndedByExited, Writer: acpEvidence(launch, acp.OutcomeCompleted),
			}}
		})
		if _, ok := exports.records[testInvoke]; !ok {
			t.Fatal("a proven recovered export was not recorded")
		}
	})
	for _, tc := range unprovenACPResults {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			exports := recoverWith(t, func(launch *runnerio.ACPWriterLaunch) CordonRecovery {
				return CordonRecovery{Outcome: CordonRecoveryExported, End: CordonEnd{
					EndedBy: CordonEndedByExited, Writer: tc.change(acpEvidence(launch, acp.OutcomeCompleted)),
				}}
			})
			if _, ok := exports.records[testInvoke]; ok {
				t.Fatal("an unproven recovered export was recorded")
			}
			if got := exports.outcomes[testInvoke]; got.Status != domain.ExecutionOutcomeFailed {
				t.Fatalf("outcome = %+v, want failed", got)
			}
		})
	}
	t.Run("canceled whatever the result says", func(t *testing.T) {
		t.Parallel()
		exports := recoverWith(t, func(launch *runnerio.ACPWriterLaunch) CordonRecovery {
			return CordonRecovery{Outcome: CordonRecoveryCanceled, End: CordonEnd{
				EndedBy: CordonEndedByCanceled, ExitCode: -1, Writer: acpEvidence(launch, acp.OutcomeCompleted),
			}}
		})
		if got := exports.outcomes[testInvoke]; got.Status != domain.ExecutionOutcomeCanceled {
			t.Fatalf("outcome = %+v, want canceled", got)
		}
	})
}

func TestACPWriterLaunchCarriesTheAdmittedProtectedPaths(t *testing.T) {
	t.Parallel()
	d, base := newACPDriver(t, &fakeCordon{}, newStubExports())
	in := orphanACP(t, d, base, nil)
	in.Inputs.ProtectedPaths = []string{"docs/plan.md", "policy/**"}
	launch, _, err := d.cordonLaunch(t.Context(), in)
	if err != nil || !slices.Equal(launch.ProtectedPaths, in.Inputs.ProtectedPaths) {
		t.Fatalf("cordonLaunch = %q, %v; want the admitted protected paths", launch.ProtectedPaths, err)
	}
}

func TestEndedACPWriterNamesItsReasonAndKeepsReportedUsage(t *testing.T) {
	t.Parallel()
	spent := func(outcome acp.Outcome, stop string) func(*runnerio.ACPWriterEvidence) {
		return func(e *runnerio.ACPWriterEvidence) {
			e.Relay.Turns = []acp.TurnResult{
				{Ordinal: 1, Outcome: acp.OutcomeCompleted, StopReason: "end_turn", Usage: &acp.Usage{InputTokens: new(int64(5))}},
				{Ordinal: 2, Outcome: outcome, StopReason: stop, Usage: &acp.Usage{InputTokens: new(int64(7))}},
			}
		}
	}
	for _, tc := range []struct {
		name    string
		endedBy CordonEndedBy
		exit    int
		change  func(*runnerio.ACPWriterEvidence)
		summary string
		status  exec.Status
		usage   []int64
	}{
		{"refused", CordonEndedByExited, 0, spent(acp.OutcomeRefused, "refusal"), "the turn was refused", exec.StatusFailed, []int64{5, 7}},
		{"cancelled turn", CordonEndedByExited, 0, spent(acp.OutcomeCancelled, "cancelled"), "the turn was cancelled", exec.StatusFailed, []int64{5, 7}},
		{"failed", CordonEndedByExited, 0, spent(acp.OutcomeFailed, "max_tokens"), "the turn failed", exec.StatusFailed, []int64{5, 7}},
		{"lost", CordonEndedByExited, 0, spent(acp.OutcomeLost, ""), "the turn's end was lost", exec.StatusFailed, []int64{5, 7}},
		{"superseded", CordonEndedByExited, 0, func(e *runnerio.ACPWriterEvidence) {
			e.Relay.Turns = []acp.TurnResult{{Ordinal: 1, Outcome: acp.OutcomeSuperseded}}
		}, "superseded", exec.StatusFailed, nil},
		{"signed out", CordonEndedByExited, 0, func(e *runnerio.ACPWriterEvidence) {
			e.SignedOut = new(true)
		}, "sign-in was refused", exec.StatusFailed, nil},
		{"nonzero exit", CordonEndedByExited, 3, spent(acp.OutcomeFailed, "max_tokens"), "exited with status 3", exec.StatusFailed, []int64{5, 7}},
		{"canceled run", CordonEndedByCanceled, -1, spent(acp.OutcomeCancelled, "cancelled"), "canceled by daemon request", exec.StatusCanceled, []int64{5, 7}},
		{"another launch's evidence", CordonEndedByExited, 0, func(e *runnerio.ACPWriterEvidence) {
			spent(acp.OutcomeRefused, "refusal")(e)
			e.Launch.RunID = "another-run"
		}, "does not prove", exec.StatusFailed, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cordon := &fakeCordon{}
			d, base := newACPDriver(t, cordon, newStubExports())
			cordon.launchFn = func(_ context.Context, launch CordonLaunch) (CordonEnd, error) {
				evidence := acpEvidence(launch.Writer, acp.OutcomeCompleted)
				evidence.End = runnerio.ACPWriterEnd{EndedBy: runnerio.ACPWriterEndedBy(tc.endedBy), ExitCode: tc.exit}
				tc.change(evidence)
				return CordonEnd{EndedBy: tc.endedBy, ExitCode: tc.exit, Writer: evidence}, nil
			}
			if err := startACP(t, d, acpSpec(base), domain.VendorInstructionDeliveryACPPrompt); err != nil {
				t.Fatal(err)
			}
			awaitPipeline(t, d)
			result, err := d.Collect(t.Context(), testInvoke)
			if err != nil || result.Status != tc.status || !strings.Contains(result.Summary, tc.summary) {
				t.Fatalf("Collect = %+v, %v; want %s saying %q", result, err, tc.status, tc.summary)
			}
			var usage []int64
			for i, m := range result.Usage {
				if m.Sequence != i+1 {
					t.Fatalf("usage = %+v, want one entry per prompt in order", result.Usage)
				}
				usage = append(usage, m.Quantity)
			}
			if !slices.Equal(usage, tc.usage) || result.ClaudeUsage != nil {
				t.Fatalf("usage = %v and Claude capture %+v, want %v and none", usage, result.ClaudeUsage, tc.usage)
			}
		})
	}
}

func TestACPWriterEvidenceOnAnotherHarnessIsRefused(t *testing.T) {
	t.Parallel()
	cordon, exports := &fakeCordon{}, newStubExports()
	d, base := newCordonDriver(t, cordon, &stubGate{}, exports)
	cordon.launchFn = func(_ context.Context, launch CordonLaunch) (CordonEnd, error) {
		if launch.Writer != nil {
			t.Errorf("a Claude launch names an ACP writer launch %+v", launch.Writer)
		}
		return CordonEnd{
			EndedBy: CordonEndedByExited, Writer: acpEvidence(&runnerio.ACPWriterLaunch{}, acp.OutcomeCompleted),
		}, nil
	}
	if err := startCordoned(t, d, cordonSpec(base)); err != nil {
		t.Fatal(err)
	}
	awaitPipeline(t, d)
	if result, err := d.Collect(t.Context(), testInvoke); err != nil || result.Status != exec.StatusFailed {
		t.Fatalf("Collect = %+v, %v; want failed", result, err)
	}
	if _, ok := exports.records[testInvoke]; ok {
		t.Fatal("an ACP result released a Claude run's candidate")
	}
}
