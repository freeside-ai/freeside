package stage

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

const testSessionID = "0f6b2c1e-8a4d-4f7b-9c3e-5d2a1b0c9e8f"

var errAdapterPort = errors.New("the adapter can't answer")

type fakeSessionAdapter struct {
	contract    domain.SessionContract
	proof       *domain.AdapterConformance
	observed    SessionObservation
	contractErr error
	proofErr    error
	inspectErr  error
	asked       []SessionRef
}

func (a *fakeSessionAdapter) SessionContract(
	domain.AdapterFragment, domain.LaunchSpec,
) (domain.SessionContract, error) {
	return a.contract, a.contractErr
}

func (a *fakeSessionAdapter) ResumeProof(context.Context, domain.SessionSide) (*domain.AdapterConformance, error) {
	return a.proof, a.proofErr
}

func (a *fakeSessionAdapter) InspectSession(_ context.Context, ref SessionRef) (SessionObservation, error) {
	a.asked = append(a.asked, ref)
	return a.observed, a.inspectErr
}

func writerAdapter(
	t *testing.T, pin func() (domain.AdapterFragment, error), capabilities ...domain.LaunchCapability,
) domain.AdapterFragment {
	t.Helper()
	adapter, err := pin()
	if err != nil {
		t.Fatal(err)
	}
	adapter.LaunchCapabilities = domain.NewLaunchCapabilitySet(
		append(adapter.LaunchCapabilities, capabilities...)...)
	if adapter.Digest, err = adapter.ComputeDigest(); err != nil {
		t.Fatal(err)
	}
	return adapter
}

func sessionSide(
	t *testing.T, id domain.InvocationID, adapter domain.AdapterFragment, model string,
) domain.SessionSide {
	t.Helper()
	launch, err := agentbaseline.Launch(domain.StageNameImplementation)
	if err != nil {
		t.Fatal(err)
	}
	selection := domain.AgentSelection{
		EncodingVersion: domain.AgentSelectionEncodingVersion,
		EnrollmentID:    "enroll-1", ModelID: model, Effort: "high", AdapterDigest: adapter.Digest,
	}
	if selection.Digest, err = selection.ComputeDigest(); err != nil {
		t.Fatal(err)
	}
	digest := func(digit string) domain.Digest { return domain.Digest("sha256:" + strings.Repeat(digit, 64)) }
	identity, manifest := domain.AuthIdentityID("auth-1"), digest("a")
	launchModel, nativeEffort := selection.LaunchValues(adapter.ClientKind)
	inputs, err := domain.NewStageInputSnapshot(domain.StageInputSnapshotInput{
		InputDigest: digest("5"), SpecificationDigest: digest("3"),
		PromptPackageDigest: digest("8"), PolicyDigest: digest("4"),
		VendorInstructions: &domain.VendorInstructionSnapshot{
			Vendor: adapter.Vendor, Delivery: domain.VendorInstructionDeliveryAppendFile,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	admission, err := domain.NewExecutionAdmission(domain.ExecutionAdmissionInput{
		InvocationID: id, RunID: "run-1", StageID: "stage-1", AttemptID: "attempt-1",
		Backend: string(domain.BackendCordonedHostProcess), BackendConfigurationDigest: digest("1"),
		OperatingMode: domain.ModeAttendedDev, CredentialMode: domain.CredentialSubscriptionContained,
		EgressProfile: domain.EgressHostOpen, ImageRef: new(domain.ImageRef("example/agent@" + string(digest("2")))),
		SpecDigest: digest("3"), PolicyDigest: digest("4"), InputDigest: digest("5"), StageInputs: &inputs,
		Base:      domain.BaseRevision{Repo: "owner/repo", RepositoryID: 42, BaseRef: "refs/heads/main", BaseSHA: "deadbeef"},
		Workspace: "ws-1", AuthIdentityID: &identity, AdmittedAt: fixedNow,
		AgentBinding: &domain.AdmissionAgentBinding{
			AgentDigest: selection.Digest, LaunchDigest: launch.Digest, TreatmentDigest: digest("6"),
			LineupRevision: digest("7"), EnrollmentID: selection.EnrollmentID, EnrollmentGeneration: 1,
			StoreManifestDigest: &manifest, EffectiveEgress: []string{"provider.example:443"},
			RouteModelID: launchModel, NativeEffort: nativeEffort,
			SelectionDigest: selection.Digest, SelectionModelID: model, SelectionEffort: selection.Effort,
			HarnessClient: adapter.ClientKind, LineageGroup: domain.LineageGroupOf(adapter.ClientKind, model),
			CostOwner: "owner-1",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return domain.SessionSide{Admission: admission, Selection: selection, Adapter: adapter, Launch: launch}
}

func resumableSide(t *testing.T, id domain.InvocationID) domain.SessionSide {
	t.Helper()
	return sessionSide(t, id, writerAdapter(t,
		agentbaseline.CodexImplementationAdapter, domain.LaunchCapExactResume), "gpt-5.6-sol")
}

func resumingAdapter(t *testing.T, side domain.SessionSide) *fakeSessionAdapter {
	t.Helper()
	proof, err := domain.NewAdapterConformance(domain.AdapterConformanceInput{
		AdapterDigest: side.Adapter.Digest, RunnerClass: domain.BackendCordonedHostProcess,
		Launch: &side.Launch.Stage, Outcome: domain.ConformancePassed,
		ProvedCapabilities: domain.LaunchCapabilitiesProvableUnder(
			domain.BackendCordonedHostProcess, side.Adapter.LaunchCapabilities),
		ProvedAt: fixedNow,
	})
	if err != nil {
		t.Fatal(err)
	}
	return &fakeSessionAdapter{
		contract: domain.SessionContract{Format: "rollout/v1", Bound: []domain.SessionFact{domain.SessionFactModel}},
		proof:    &proof, observed: SessionObservation{State: domain.SessionStateValid, SessionID: testSessionID},
	}
}

func decide(
	t *testing.T, adapter SessionAdapter, predecessor, successor domain.SessionSide, sessionID string,
) SessionDecision {
	t.Helper()
	decision, err := DecideSession(t.Context(), adapter, predecessor, successor, sessionID)
	if err != nil {
		t.Fatalf("DecideSession: %v", err)
	}
	return decision
}

func TestSessionResumePrecondition(t *testing.T) {
	t.Parallel()
	side := resumableSide(t, testInvoke)
	otherModel := sessionSide(t, testInvoke, side.Adapter, "gpt-5.6-terra")
	unbind := func(a *fakeSessionAdapter) { a.contract.Bound = nil }
	for name, test := range map[string]struct {
		predecessor, successor domain.SessionSide
		mutate                 func(*fakeSessionAdapter)
		sessionID              string
		want                   error
		inspected              bool
	}{
		"proven exact session": {side, side, nil, testSessionID, nil, true},
		"another invocation": {
			resumableSide(t, "inv-0"), side, nil, testSessionID, ErrResumeAcrossInvocations, true,
		},
		"another selection that matches": {
			otherModel, side, unbind, testSessionID, ErrResumeAcrossSelections, true,
		},
		"state missing": {side, side, func(a *fakeSessionAdapter) {
			a.observed = SessionObservation{State: domain.SessionStateMissing}
		}, testSessionID, ErrSessionStateMissing, true},
		"state corrupt": {side, side, func(a *fakeSessionAdapter) {
			a.observed.State = domain.SessionStateCorrupt
		}, testSessionID, ErrSessionStateCorrupt, true},
		"another session's state": {side, side, func(a *fakeSessionAdapter) {
			a.observed.SessionID = "11111111-2222-4333-8444-555555555555"
		}, testSessionID, ErrSessionStateCorrupt, true},
		"no journalled session": {side, side, nil, "", ErrSessionStateMissing, false},
		"no adapter proof": {side, side, func(a *fakeSessionAdapter) {
			a.proof = nil
		}, testSessionID, ErrFreshInvocationRequired, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			adapter := resumingAdapter(t, side)
			if test.mutate != nil {
				test.mutate(adapter)
			}
			decision := decide(t, adapter, test.predecessor, test.successor, test.sessionID)
			if err := decision.ResumePrecondition(); !errors.Is(err, test.want) {
				t.Errorf("ResumePrecondition = %v, want %v", err, test.want)
			}
			want := []SessionRef(nil)
			if test.inspected {
				want = []SessionRef{{test.predecessor.Admission.InvocationID, testSessionID}}
			}
			if !reflect.DeepEqual(adapter.asked, want) {
				t.Errorf("inspected %v, want %v", adapter.asked, want)
			}
		})
	}
	if err := (SessionDecision{}).ResumePrecondition(); !errors.Is(err, domain.ErrInvalidSessionContinuation) {
		t.Errorf("zero decision's ResumePrecondition = %v, want %v", err, domain.ErrInvalidSessionContinuation)
	}
}

func TestWriterPinsRequireAFreshInvocation(t *testing.T) {
	t.Parallel()
	codex := sessionSide(t, testInvoke, writerAdapter(t, agentbaseline.CodexImplementationAdapter), "gpt-5.6-sol")
	claude := sessionSide(t, testInvoke, writerAdapter(t, agentbaseline.ClaudeWardAdapter), "claude-opus-5-5")
	for name, test := range map[string]struct {
		predecessor domain.SessionSide
		want        domain.SessionReason
	}{
		"the Codex writer's own session": {codex, domain.SessionReasonAdapterProofMissing},
		"a Claude writer's session":      {claude, domain.SessionReasonAdapterDiffers},
	} {
		adapter := resumingAdapter(t, codex)
		got := decide(t, adapter, test.predecessor, codex, testSessionID).Evidence()
		if got.Outcome != domain.SessionFreshInvocationRequired || got.Reason != test.want {
			t.Errorf("%s: %q because %q, want a fresh invocation because %q", name, got.Outcome, got.Reason, test.want)
		}
		if len(adapter.asked) != 0 {
			t.Errorf("%s: inspected %v, want nothing", name, adapter.asked)
		}
	}
}

func TestSessionPortFailureIsNoDecision(t *testing.T) {
	t.Parallel()
	side := resumableSide(t, testInvoke)
	for name, fail := range map[string]func(*fakeSessionAdapter){
		"contract":   func(a *fakeSessionAdapter) { a.contractErr = errAdapterPort },
		"proof":      func(a *fakeSessionAdapter) { a.proofErr = errAdapterPort },
		"inspection": func(a *fakeSessionAdapter) { a.inspectErr = errAdapterPort },
	} {
		adapter := resumingAdapter(t, side)
		fail(adapter)
		got, err := DecideSession(t.Context(), adapter, side, side, testSessionID)
		if !errors.Is(err, errAdapterPort) || got != (SessionDecision{}) {
			t.Errorf("%s: DecideSession = %+v, %v; want no decision and %v", name, got, err, errAdapterPort)
		}
	}
}

func TestDecideSessionRefusesUnadmittedSidesBeforeTheAdapter(t *testing.T) {
	t.Parallel()
	side := resumableSide(t, testInvoke)
	unadmitted := side
	unadmitted.Selection = sessionSide(t, testInvoke, side.Adapter, "gpt-5.6-terra").Selection
	for name, sides := range map[string][2]domain.SessionSide{
		"predecessor": {unadmitted, side}, "successor": {side, unadmitted},
	} {
		adapter := resumingAdapter(t, side)
		adapter.contractErr = errAdapterPort
		_, err := DecideSession(t.Context(), adapter, sides[0], sides[1], testSessionID)
		if !errors.Is(err, domain.ErrAdmissionDerivationMismatch) {
			t.Errorf("%s: DecideSession = %v, want %v", name, err, domain.ErrAdmissionDerivationMismatch)
		}
	}
}

func continuationOf(t *testing.T, predecessor domain.InvocationID, state domain.SessionState) *domain.SessionContinuation {
	t.Helper()
	successor := resumableSide(t, testInvoke)
	adapter := resumingAdapter(t, successor)
	adapter.observed.State = state
	evidence := decide(t, adapter, resumableSide(t, predecessor), successor, testSessionID).Evidence()
	return &evidence
}

func TestIntentKeepsContinuationEvidence(t *testing.T) {
	t.Parallel()
	d := newTestDriver(t, &stubGate{}, newStubExports())
	in := testHandoffIntent(t, d)
	if _, found := intentFields(t, in)["continuation"]; found {
		t.Error("an ordinary start records continuation evidence")
	}
	in.Continuation = continuationOf(t, testInvoke, domain.SessionStateMissing)
	if err := d.saveIntent(in); err != nil {
		t.Fatal(err)
	}
	got, err := d.loadIntent(t.Context(), testInvoke)
	if err != nil || !reflect.DeepEqual(got.Continuation, in.Continuation) {
		t.Fatalf("loaded continuation = %+v, %v; want %+v", got.Continuation, err, in.Continuation)
	}
	for name, mutate := range map[string]func(*domain.SessionContinuation){
		"an altered outcome": func(c *domain.SessionContinuation) { c.Outcome = domain.SessionResumeCompatible },
		"another invocation": func(c *domain.SessionContinuation) {
			c.InvocationID, c.PredecessorInvocationID = "inv-9", "inv-9"
		},
	} {
		changed := *in.Continuation
		mutate(&changed)
		body, err := json.Marshal(changed)
		if err != nil {
			t.Fatal(err)
		}
		fields := intentFields(t, in)
		fields["continuation"] = body
		if err := decodeFields(t, fields); err == nil {
			t.Errorf("%s: the intent decoded", name)
		}
	}
}

func TestRecoveryLaunchesNoSavedContinuation(t *testing.T) {
	t.Parallel()
	for _, ph := range []phase{phaseSeeding, phaseRunning} {
		for _, state := range domain.AllSessionStates {
			t.Run(string(ph)+"/"+string(state), func(t *testing.T) {
				t.Parallel()
				cordon := &fakeCordon{startedFn: func(string) (bool, error) { return false, nil }}
				exports := newStubExports()
				d, base := newCordonDriver(t, cordon, &stubGate{}, exports)
				in := orphanWithSpec(t, d, ph, nil, cordonSpec(base))
				in.Continuation = continuationOf(t, testInvoke, state)
				if err := d.saveIntent(in); err != nil {
					t.Fatal(err)
				}
				for range 2 {
					if _, err := inspectRecovered(t, t.Context(), d, testInvoke); !errors.Is(err, ErrResumeNotRelaunchable) {
						t.Fatalf("Inspect = %v, want %v", err, ErrResumeNotRelaunchable)
					}
				}
				if err := replayStart(t, d, in.Spec); !errors.Is(err, exec.ErrDuplicateStart) {
					t.Errorf("replayed start = %v, want %v", err, exec.ErrDuplicateStart)
				}
				got, err := d.loadIntent(t.Context(), testInvoke)
				if err != nil || got.Phase != ph || got.HandedOver {
					t.Errorf("intent = %q, handed over %t, %v; want it unchanged", got.Phase, got.HandedOver, err)
				}
				if launches, _, _, _ := cordon.snapshot(); len(launches) != 0 || len(exports.outcomes) != 0 {
					t.Errorf("launches = %d, outcomes = %v; want none", len(launches), exports.outcomes)
				}
			})
		}
	}
}

func TestStartupHoldsASavedContinuationForAStop(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		cordoned bool
		phase    phase
	}{
		"cordoned seeding": {true, phaseSeeding},
		"ward seeding":     {false, phaseSeeding},
		"ward running":     {false, phaseRunning},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			cordon := &fakeCordon{
				startedFn: func(string) (bool, error) { return false, nil },
				cancelErr: ErrCordonNoRun,
			}
			gate := &stubGate{
				handoffStarted: func(string) (bool, error) { return false, nil },
				cancelFn:       func(string) error { return runnerio.ErrJournalRecordNotFound },
			}
			d, base := newCordonDriver(t, cordon, gate, newStubExports())
			spec := specFor(testInvoke)
			if test.cordoned {
				spec = cordonSpec(base)
			}
			in := orphanWithSpec(t, d, test.phase, nil, spec)
			in.Continuation = continuationOf(t, testInvoke, domain.SessionStateValid)
			if err := d.saveIntent(in); err != nil {
				t.Fatal(err)
			}
			report, err := d.Reconcile(ctx, nil)
			if err != nil || len(report.Quarantined) != 0 || len(report.Held) != 1 ||
				!errors.Is(report.Held[0].Err, ErrResumeNotRelaunchable) {
				t.Fatalf("Reconcile = %+v, %v; want the intent held", report, err)
			}
			if _, err := inspectRecovered(t, ctx, d, testInvoke); !errors.Is(err, ErrResumeNotRelaunchable) {
				t.Errorf("Inspect = %v, want %v", err, ErrResumeNotRelaunchable)
			}
			stop := d.Cancel
			if test.cordoned {
				stop = d.CancelAndConfirm
			}
			if err := stop(ctx, testInvoke); err != nil {
				t.Fatalf("stop: %v", err)
			}
			got, err := d.loadIntent(ctx, testInvoke)
			if err != nil || got.Phase != phaseCommitted || got.Result.Status != exec.StatusCanceled {
				t.Errorf("stopped intent = %q, %+v, %v; want it canceled", got.Phase, got.Result, err)
			}
			if launches, _, _, _ := cordon.snapshot(); len(launches) != 0 {
				t.Errorf("launches = %d, want none", len(launches))
			}
		})
	}
}

func replayStart(t *testing.T, d *Driver, spec exec.StartSpec) error {
	t.Helper()
	return d.StartWithInputs(t.Context(), testInvoke, spec, func(context.Context) (exec.StageInputs, error) {
		t.Error("the replay loaded its inputs")
		return exec.StageInputs{}, errors.New("not loaded")
	})
}

func TestRecoveryLaunchesAFreshInvocationOnce(t *testing.T) {
	t.Parallel()
	cordon := &fakeCordon{launchFn: func(context.Context, CordonLaunch) (CordonEnd, error) {
		return CordonEnd{}, ErrCordonDetached
	}}
	d, base := newCordonDriver(t, cordon, &stubGate{}, newStubExports())
	in := orphanWithSpec(t, d, phaseSeeding, nil, cordonSpec(base))
	in.Continuation = continuationOf(t, "inv-0", domain.SessionStateValid)
	if err := d.saveIntent(in); err != nil {
		t.Fatal(err)
	}
	if _, err := inspectRecovered(t, t.Context(), d, testInvoke); err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	awaitPipeline(t, d)
	if launches, _, _, _ := cordon.snapshot(); len(launches) != 1 {
		t.Errorf("launches = %d, want the invocation's own one", len(launches))
	}
}
