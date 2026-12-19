package stage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

func TestRecordOutcomeCarriesFailureCause(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status exec.Status
		cause  domain.FailureCause
		want   domain.FailureCause
	}{
		{"failed with a cause", exec.StatusFailed, domain.FailureCauseQuota, domain.FailureCauseQuota},
		{"failed without a cause", exec.StatusFailed, "", domain.FailureCauseUnknown},
		{"canceled", exec.StatusCanceled, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			exports := newStubExports()
			d := newTestDriver(t, &stubGate{}, exports)
			in := intent{InvocationID: testInvoke, Spec: testStartSpec()}
			result := exec.StageResult{
				InvocationID: testInvoke, Status: tc.status, Summary: "stage ended", Cause: tc.cause,
			}
			if err := d.recordOutcome(ctx, in, result); err != nil {
				t.Fatalf("recordOutcome: %v", err)
			}
			outcome := exports.outcomes[testInvoke]
			if outcome.Cause != tc.want {
				t.Fatalf("recorded cause = %q, want %q", outcome.Cause, tc.want)
			}
			if err := outcome.Validate(); err != nil {
				t.Fatalf("recorded outcome invalid: %v", err)
			}
			if err := d.authenticateOutcome(ctx, in, result); err != nil {
				t.Fatalf("authenticateOutcome: %v", err)
			}
		})
	}
}

func TestRecordOutcomeConvergesOnCauselessStoredOutcome(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	exports := newStubExports()
	d := newTestDriver(t, &stubGate{}, exports)
	in := intent{InvocationID: testInvoke, Spec: testStartSpec()}
	exports.outcomes[testInvoke] = domain.ExecutionOutcome{
		InvocationID: testInvoke, AdmissionID: in.Spec.AdmissionID,
		Status: domain.ExecutionOutcomeFailed, Summary: "stage ended", RecordedAt: fixedNow,
	}
	result := exec.StageResult{InvocationID: testInvoke, Status: exec.StatusFailed, Summary: "stage ended"}
	if err := d.recordOutcome(ctx, in, result); err != nil {
		t.Fatalf("replay against a causeless stored outcome: %v", err)
	}
	if err := d.authenticateOutcome(ctx, in, result); err != nil {
		t.Fatalf("authenticate against a causeless stored outcome: %v", err)
	}

	result.Cause = domain.FailureCauseQuota
	if err := d.recordOutcome(ctx, in, result); !errors.Is(err, domain.ErrImmutableTransition) {
		t.Fatalf("replay with a different cause = %v, want ErrImmutableTransition", err)
	}
}

func TestRecoverExportedKeepsRecordedFailureCause(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	exports := newStubExports()
	d := newTestDriver(t, &stubGate{}, exports)
	if err := exports.RecordExecutionOutcome(ctx, domain.ExecutionOutcome{
		InvocationID: testInvoke, AdmissionID: testStartSpec().AdmissionID,
		Status: domain.ExecutionOutcomeFailed, Summary: "quota exhausted",
		Cause: domain.FailureCauseQuota, RecordedAt: fixedNow,
	}); err != nil {
		t.Fatalf("seed prior failed outcome: %v", err)
	}
	orphan(t, d, phaseExported, &releasedExport{
		Dir: filepath.Join(os.TempDir(),
			"freeside-handoff-"+testRunIDFor(testInvoke)+"-out-gone-cause"),
		Manifest:        export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}},
		ObservedBaseSHA: testBase.BaseSHA,
	})

	for range 2 {
		reconcileClean(t, ctx, d)
	}
	in, err := d.loadIntent(ctx, testInvoke)
	if err != nil || in.Result == nil {
		t.Fatalf("recovered intent = %+v (err=%v)", in, err)
	}
	if in.Result.Cause != domain.FailureCauseQuota {
		t.Fatalf("recovered result cause = %q, want quota", in.Result.Cause)
	}
	if err := d.authenticateOutcome(ctx, in, *in.Result); err != nil {
		t.Fatalf("recovered result does not authenticate: %v", err)
	}
}

func TestAdoptRecordedOutcomeKeepsFailureCause(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	exports := newStubExports()
	d := newTestDriver(t, &stubGate{}, exports)
	in := orphan(t, d, phaseExported, &releasedExport{
		Dir: filepath.Join(os.TempDir(),
			"freeside-handoff-"+testRunIDFor(testInvoke)+"-out-gone-adopt-cause"),
		Manifest:        export.Manifest{Version: export.ManifestVersion, Entries: []export.Entry{}},
		ObservedBaseSHA: testBase.BaseSHA,
	})
	outcome := domain.ExecutionOutcome{
		InvocationID: testInvoke, AdmissionID: testStartSpec().AdmissionID,
		Status: domain.ExecutionOutcomeFailed, Summary: "quota exhausted",
		Cause: domain.FailureCauseQuota, RecordedAt: fixedNow,
	}
	if err := d.adoptRecordedOutcome(ctx, in, outcome); err != nil {
		t.Fatalf("adoptRecordedOutcome: %v", err)
	}
	adopted, err := d.loadIntent(ctx, testInvoke)
	if err != nil || adopted.Result == nil {
		t.Fatalf("adopted intent = %+v (err=%v)", adopted, err)
	}
	if adopted.Result.Cause != domain.FailureCauseQuota {
		t.Fatalf("adopted result cause = %q, want quota", adopted.Result.Cause)
	}
}

type cancelThenFailSeeder struct {
	cancel context.CancelFunc
	err    error
}

func (s cancelThenFailSeeder) FetchBase(_ context.Context, _, _, _, _ string) error {
	s.cancel()
	return s.err
}

func (s cancelThenFailSeeder) FetchBaseWorktree(_ context.Context, _, _, _, _ string) error {
	s.cancel()
	return s.err
}

func TestPipelineFailureCauseClassification(t *testing.T) {
	t.Parallel()
	refused := func(d *Driver, _ context.CancelFunc) {
		d.provider = testProvider{
			volumes:            stubVolumes{volume: testAuthVol},
			handoffInputMutate: func(in *ProviderHandoffInput) { in.Spec.AuthIdentityID = "" },
		}
	}
	seedErr := func(err error) func(*Driver, context.CancelFunc) {
		return func(d *Driver, _ context.CancelFunc) { d.seeder = stubSeeder{err: err} }
	}
	canceledSeedErr := func(err error) func(*Driver, context.CancelFunc) {
		return func(d *Driver, cancel context.CancelFunc) {
			d.seeder = cancelThenFailSeeder{cancel: cancel, err: err}
		}
	}
	writerExit := func(d *Driver, _ context.CancelFunc) {
		gate := &stubGate{
			handoffFn: func(runnerio.HandoffSpec) (*runnerio.HandoffResult, error) { return nil, runnerio.ErrWriterFailed },
			recoverFn: func(string, runnerio.HandoffSpec) (*runnerio.RecoveryResult, error) {
				return &runnerio.RecoveryResult{Outcome: runnerio.RecoveryFailed, FailureStatus: 1}, nil
			},
		}
		d.gate, d.wardLauncher = gate, gate
	}
	for _, tc := range []struct {
		name        string
		setup       func(*Driver, context.CancelFunc)
		want        domain.FailureCause
		wantSummary string
	}{
		{"refused handoff spec", refused, domain.FailureCauseInvalidConfiguration, ""},
		{
			"seed base left branch",
			seedErr(errors.Join(ErrSeedRefused, ErrSeedBaseLeftBranch, errors.New("base absent"))),
			domain.FailureCauseBaseLeftBranch,
			"base absent",
		},
		{
			"seed base left branch after cancel",
			canceledSeedErr(errors.Join(ErrSeedRefused, ErrSeedBaseLeftBranch, errors.New("base absent"))),
			domain.FailureCauseUnknown,
			"base absent",
		},
		{
			"seed refused for other reason",
			seedErr(errors.Join(ErrSeedRefused, errors.New("403 forbidden"))),
			domain.FailureCauseUnknown,
			"403 forbidden",
		},
		{"writer exit", writerExit, domain.FailureCauseUnknown, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			runCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			outcomes := newStubExports()
			d := newTestDriver(t, &stubGate{}, outcomes)
			d.seeder = &recordingSeeder{}
			in := orphan(t, d, phaseSeeding, nil)
			tc.setup(d, cancel)
			d.runPipeline(runCtx, in)
			got, err := d.Collect(ctx, testInvoke)
			if err != nil || got.Status != exec.StatusFailed {
				t.Fatalf("result = %+v, %v; want failed", got, err)
			}
			if tc.wantSummary != "" && !strings.Contains(got.Summary, tc.wantSummary) {
				t.Fatalf("summary = %q, want substring %q", got.Summary, tc.wantSummary)
			}
			if outcome := outcomes.outcomes[testInvoke]; outcome.Cause != tc.want {
				t.Fatalf("recorded cause = %q, want %q", outcome.Cause, tc.want)
			}
		})
	}
}

func TestStartRefusalCauseClassification(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		setup           func(*Driver, *exec.StartSpec)
		wantResultCause domain.FailureCause
		wantOutcome     domain.FailureCause
	}{
		{
			name: "prompt refusal stays unknown",
			setup: func(d *Driver, _ *exec.StartSpec) {
				d.provider = refusingProvider{
					testProvider: testProvider{volumes: stubVolumes{volume: testAuthVol}},
					refusal:      errors.Join(ErrUnsupportedStart, errors.New("prompt exceeds limit")),
				}
			},
			wantResultCause: "",
			wantOutcome:     domain.FailureCauseUnknown,
		},
		{
			name: "registry policy refusal records invalid_configuration",
			setup: func(_ *Driver, spec *exec.StartSpec) {
				spec.EgressProfile = domain.EgressProviderRegistry
			},
			wantResultCause: domain.FailureCauseInvalidConfiguration,
			wantOutcome:     domain.FailureCauseInvalidConfiguration,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			outcomes := newStubExports()
			d := newTestDriver(t, &stubGate{}, outcomes)
			spec := testStartSpec()
			tc.setup(d, &spec)
			inputs := stageInputsWithBodies(
				t, &spec, []byte("spec"), []byte("prompt"),
				[]byte(`[{"key":"paths","value":"daemon/**"}]`),
			)
			load := func(context.Context) (exec.StageInputs, error) { return inputs, nil }
			if err := d.StartWithInputs(ctx, testInvoke, spec, load); err != nil {
				t.Fatalf("StartWithInputs: %v", err)
			}
			got, err := d.Collect(ctx, testInvoke)
			if err != nil || got.Status != exec.StatusFailed || got.Cause != tc.wantResultCause {
				t.Fatalf("Collect = %+v, %v; want failed with cause %q", got, err, tc.wantResultCause)
			}
			if outcome := outcomes.outcomes[testInvoke]; outcome.Cause != tc.wantOutcome {
				t.Fatalf("recorded outcome cause = %q, want %q", outcome.Cause, tc.wantOutcome)
			}
		})
	}
}
