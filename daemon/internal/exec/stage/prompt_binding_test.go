package stage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

type templatedCordonProvider struct {
	cordonProvider
	template string
}

func (p templatedCordonProvider) RenderPrompt(inputs ProviderPromptInputs) (string, error) {
	base, err := p.cordonProvider.RenderPrompt(inputs)
	if err != nil {
		return "", err
	}
	return p.template + "\n" + base, nil
}

func openTemplatedDriver(
	t *testing.T,
	dir, seedRoot, exportRoot, runsRoot, template string,
	seeder Seeder,
	cordon *fakeCordon,
	exports *stubExports,
	authority AdmissionAuthority,
) *Driver {
	t.Helper()
	if authority == nil {
		authority = stubAuthority{}
	}
	d, err := New(Config{
		ErrorPrefix:     "test driver",
		DisplayName:     "Test",
		Provider:        templatedCordonProvider{cordonProvider: cordonProvider{testProvider: testProvider{volumes: stubVolumes{volume: testAuthVol}}}, template: template},
		CredentialMount: testCredentialMountPolicy,
		Lifetime:        context.Background(),
		Dir:             dir,
		SeedRoot:        seedRoot,
		ExportRoot:      exportRoot,
		Gate:            &stubGate{},
		Seeder:          seeder,
		Exports:         exports,
		ImportStarts:    exports,
		LaunchPrompts:   exports,
		Outcomes:        exports,
		Cordons:         map[domain.ExecutionHostID]CordonGate{domain.DaemonHostID: cordon},
		CordonRunsRoot:  runsRoot,
		Authority:       authority,
		Artifacts:       newStubArtifacts(),
		Now:             func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = d.Close(context.Background()) })
	return d
}

func TestStartedWriterAuthenticatesBoundPromptAcrossTemplateChange(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	cordon := &fakeCordon{}
	exports := newStubExports()
	d1, base := newCordonDriver(t, cordon, &stubGate{}, exports)
	d1.provider = templatedCordonProvider{
		cordonProvider: cordonProvider{testProvider: testProvider{volumes: stubVolumes{volume: testAuthVol}}},
		template:       "template-v1",
	}
	started := make(chan struct{})
	cordon.launchFn = func(context.Context, CordonLaunch) (CordonEnd, error) {
		close(started)
		return CordonEnd{}, ErrCordonDetached
	}
	if err := startCordoned(t, d1, cordonSpec(base)); err != nil {
		t.Fatalf("startCordoned: %v", err)
	}
	<-started
	awaitPipeline(t, d1)
	if err := d1.Close(ctx); err != nil {
		t.Fatal(err)
	}

	runID := testRunIDFor(testInvoke)
	cordon.recoverFn = func(req CordonExportRequest) (CordonRecovery, error) {
		return CordonRecovery{
			Outcome: CordonRecoveryExported,
			Export:  cordonExport(t, cordon.runsRoot, runID, base),
		}, nil
	}

	d2 := openTemplatedDriver(t, d1.dir, d1.seedRoot, d1.exportRoot, cordon.runsRoot, "template-v2", d1.seeder, cordon, exports, nil)
	report, err := d2.Reconcile(ctx, nil)
	if err != nil {
		t.Fatalf("d2.Reconcile: %v", err)
	}
	if len(report.Quarantined) != 0 {
		t.Fatalf("d2.Reconcile quarantined started writer: %+v", report.Quarantined)
	}
	if _, err := d2.loadIntent(ctx, testInvoke); err != nil {
		t.Fatalf("d2.loadIntent: %v", err)
	}
	if err := d2.reconcileIntent(ctx, func() intent {
		in, err := d2.loadIntent(ctx, testInvoke)
		if err != nil {
			t.Fatal(err)
		}
		return in
	}()); err != nil {
		t.Fatalf("d2.reconcileIntent: %v", err)
	}
	res, err := d2.Collect(ctx, testInvoke)
	if err != nil || res.Status != exec.StatusCompleted {
		t.Fatalf("d2.Collect = %+v, %v; want completed", res, err)
	}
	if err := d2.Close(ctx); err != nil {
		t.Fatal(err)
	}

	d3 := openTemplatedDriver(t, d1.dir, d1.seedRoot, d1.exportRoot, cordon.runsRoot, "template-v3", d1.seeder, cordon, exports, nil)
	report3, err := d3.Reconcile(ctx, nil)
	if err != nil {
		t.Fatalf("d3.Reconcile: %v", err)
	}
	if len(report3.Quarantined) != 0 || len(report3.Held) != 0 {
		t.Fatalf("d3.Reconcile = %+v, want clean committed intent", report3)
	}
	res3, err := d3.Collect(ctx, testInvoke)
	if err != nil || res3.Status != exec.StatusCompleted || res3.HeadSHA != res.HeadSHA {
		t.Fatalf("d3.Collect = %+v, %v; want committed head %s", res3, err, res.HeadSHA)
	}
}

func TestBoundPromptGateRefusesTamperedPromptHoldsOnLookupErrorAndRefusesStartedReplacement(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	t.Run("tampered prompt on disk fails closed", func(t *testing.T) {
		t.Parallel()
		cordon := &fakeCordon{}
		exports := newStubExports()
		d, base := newCordonDriver(t, cordon, &stubGate{}, exports)
		cordon.launchFn = func(context.Context, CordonLaunch) (CordonEnd, error) {
			return CordonEnd{}, ErrCordonDetached
		}
		if err := startCordoned(t, d, cordonSpec(base)); err != nil {
			t.Fatal(err)
		}
		awaitPipeline(t, d)
		runID := testRunIDFor(testInvoke)
		body, err := os.ReadFile(d.intentPath(runID))
		if err != nil {
			t.Fatal(err)
		}
		in, err := decodeIntent(body)
		if err != nil {
			t.Fatal(err)
		}
		in.Prompt = "tampered prompt"
		if err := d.saveIntent(in); err != nil {
			t.Fatal(err)
		}
		if _, err := d.loadIntent(ctx, testInvoke); !errors.Is(err, ErrUnsupportedStart) {
			t.Fatalf("loadIntent(tampered prompt) = %v, want ErrUnsupportedStart", err)
		}
	})

	t.Run("binding lookup error holds instead of quarantining", func(t *testing.T) {
		t.Parallel()
		cordon := &fakeCordon{}
		exports := newStubExports()
		d, base := newCordonDriver(t, cordon, &stubGate{}, exports)
		cordon.launchFn = func(context.Context, CordonLaunch) (CordonEnd, error) {
			return CordonEnd{}, ErrCordonDetached
		}
		if err := startCordoned(t, d, cordonSpec(base)); err != nil {
			t.Fatal(err)
		}
		awaitPipeline(t, d)
		exports.mu.Lock()
		exports.launchPromptLookupEr = errors.New("database busy")
		exports.mu.Unlock()
		report, err := d.Reconcile(ctx, nil)
		if err != nil {
			t.Fatalf("Reconcile: %v", err)
		}
		if len(report.Quarantined) != 0 || len(report.Held) != 1 {
			t.Fatalf("Reconcile = %+v, want 0 quarantined and 1 held", report)
		}
	})

	t.Run("cannot replace binding when cordon reports run started", func(t *testing.T) {
		t.Parallel()
		cordon := &fakeCordon{startedFn: func(string) (bool, error) { return true, nil }}
		exports := newStubExports()
		d, base := newCordonDriver(t, cordon, &stubGate{}, exports)
		exports.launchPrompts[testInvoke] = domain.LaunchPromptBinding{
			InvocationID: testInvoke,
			PromptDigest: promptDigest("original prompt"),
			BoundAt:      fixedNow,
		}
		spec := cordonSpec(base)
		in := intent{InvocationID: testInvoke, RunID: testRunIDFor(testInvoke), Spec: spec, Prompt: "new prompt"}
		err := d.bindLaunchPrompt(ctx, cordon, in)
		if !errors.Is(err, ErrUnsupportedStart) {
			t.Fatalf("bindLaunchPrompt(started=true) = %v, want ErrUnsupportedStart", err)
		}
		if got := exports.launchPrompts[testInvoke].PromptDigest; got != promptDigest("original prompt") {
			t.Fatalf("binding was overwritten to %s", got)
		}

		cordon.startedFn = func(string) (bool, error) { return false, nil }
		if err := d.bindLaunchPrompt(ctx, cordon, in); err != nil {
			t.Fatalf("bindLaunchPrompt(started=false): %v", err)
		}
		if got := exports.launchPrompts[testInvoke].PromptDigest; got != promptDigest("new prompt") {
			t.Fatalf("binding = %s, want replaced digest %s", got, promptDigest("new prompt"))
		}
	})
}

func TestUnstartedIntentsReAdmitWithCurrentRenderAndStillRefuseAdmissionMismatch(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	t.Run("phaseSeeding stale prompt launches with current render without disk rewrite on load", func(t *testing.T) {
		t.Parallel()
		cordon := &fakeCordon{}
		exports := newStubExports()
		d1, base := newCordonDriver(t, cordon, &stubGate{}, exports)
		runID := testRunIDFor(testInvoke)
		spec := cordonSpec(base)
		inputs := stageInputs(t, &spec)
		instructions, err := runnerio.VendorInstructionsFromStageInputs(inputs)
		if err != nil {
			t.Fatal(err)
		}
		seeding := intent{
			InvocationID:   testInvoke,
			RunID:          runID,
			Phase:          phaseSeeding,
			Spec:           spec,
			Seed:           d1.seedRoot + "/" + runID,
			Prompt:         "stale-template-v1 prompt",
			PromptDelivery: PromptFileV8,
			Inputs:         durableInputsFrom(inputs),
			Instructions:   instructions,
			RecordedAt:     fixedNow,
			CommitDate:     fixedNow,
		}
		if err := d1.saveIntent(seeding); err != nil {
			t.Fatal(err)
		}
		onDiskBefore, err := os.ReadFile(d1.intentPath(runID))
		if err != nil {
			t.Fatal(err)
		}

		cordon.exportFn = func(CordonExportRequest) (CordonExport, error) {
			return cordonExport(t, cordon.runsRoot, runID, base), nil
		}
		d2 := openTemplatedDriver(t, d1.dir, d1.seedRoot, d1.exportRoot, cordon.runsRoot, "template-v2", d1.seeder, cordon, exports, nil)

		loaded, err := d2.loadIntent(ctx, testInvoke)
		if err != nil {
			t.Fatalf("loadIntent(seeding stale prompt): %v", err)
		}
		if !strings.HasPrefix(loaded.Prompt, "template-v2\n") {
			t.Fatalf("loaded seeding prompt = %q, want template-v2 prefix", loaded.Prompt)
		}
		onDiskAfterLoad, err := os.ReadFile(d1.intentPath(runID))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(onDiskBefore, onDiskAfterLoad) {
			t.Fatal("loadIntent rewrote the seeding intent file on disk")
		}

		report, err := d2.Reconcile(ctx, nil)
		if err != nil {
			t.Fatalf("Reconcile: %v", err)
		}
		if len(report.Quarantined) != 0 {
			t.Fatalf("Reconcile quarantined seeding intent: %+v", report.Quarantined)
		}
		awaitPipeline(t, d2)
		launches, _, _, _ := cordon.snapshot()
		if len(launches) != 1 || !strings.HasPrefix(string(launches[0].Prompt), "template-v2\n") {
			t.Fatalf("launches = %+v, want one launch with template-v2 prompt", launches)
		}
		res, err := d2.Collect(ctx, testInvoke)
		if err != nil || res.Status != exec.StatusCompleted {
			t.Fatalf("Collect = %+v, %v; want completed", res, err)
		}
	})

	t.Run("unstarted phaseRunning relaunches with current render and replaces binding", func(t *testing.T) {
		t.Parallel()
		cordon := &fakeCordon{startedFn: func(string) (bool, error) { return false, nil }}
		exports := newStubExports()
		d1, base := newCordonDriver(t, cordon, &stubGate{}, exports)
		d1.provider = templatedCordonProvider{
			cordonProvider: cordonProvider{testProvider: testProvider{volumes: stubVolumes{volume: testAuthVol}}},
			template:       "template-v1",
		}
		cordon.launchFn = func(context.Context, CordonLaunch) (CordonEnd, error) {
			return CordonEnd{}, ErrCordonDetached
		}
		if err := startCordoned(t, d1, cordonSpec(base)); err != nil {
			t.Fatal(err)
		}
		awaitPipeline(t, d1)
		if err := d1.Close(ctx); err != nil {
			t.Fatal(err)
		}
		oldBinding := exports.launchPrompts[testInvoke]

		runID := testRunIDFor(testInvoke)
		cordon.launchFn = func(context.Context, CordonLaunch) (CordonEnd, error) {
			return CordonEnd{EndedBy: CordonEndedByExited}, nil
		}
		cordon.exportFn = func(CordonExportRequest) (CordonExport, error) {
			return cordonExport(t, cordon.runsRoot, runID, base), nil
		}
		d2 := openTemplatedDriver(t, d1.dir, d1.seedRoot, d1.exportRoot, cordon.runsRoot, "template-v2", d1.seeder, cordon, exports, nil)
		report, err := d2.Reconcile(ctx, nil)
		if err != nil {
			t.Fatalf("Reconcile: %v", err)
		}
		if len(report.Quarantined) != 0 {
			t.Fatalf("Reconcile quarantined unstarted phaseRunning: %+v", report.Quarantined)
		}
		in, err := d2.loadIntent(ctx, testInvoke)
		if err != nil {
			t.Fatalf("loadIntent: %v", err)
		}
		if err := d2.reconcileIntent(ctx, in); err != nil {
			t.Fatalf("reconcileIntent: %v", err)
		}
		awaitPipeline(t, d2)
		launches, _, _, _ := cordon.snapshot()
		if len(launches) != 2 || !strings.HasPrefix(string(launches[1].Prompt), "template-v2\n") {
			t.Fatalf("second launch prompt = %q, want template-v2", launches[len(launches)-1].Prompt)
		}
		newBinding := exports.launchPrompts[testInvoke]
		if newBinding.PromptDigest == oldBinding.PromptDigest {
			t.Fatalf("binding digest stayed %s, want updated digest", newBinding.PromptDigest)
		}
		res, err := d2.Collect(ctx, testInvoke)
		if err != nil || res.Status != exec.StatusCompleted {
			t.Fatalf("Collect = %+v, %v; want completed", res, err)
		}
	})

	t.Run("admission mismatch still fails closed on seeding and bound running intents", func(t *testing.T) {
		t.Parallel()
		cordon := &fakeCordon{}
		exports := newStubExports()
		d1, base := newCordonDriver(t, cordon, &stubGate{}, exports)
		cordon.launchFn = func(context.Context, CordonLaunch) (CordonEnd, error) {
			return CordonEnd{}, ErrCordonDetached
		}
		if err := startCordoned(t, d1, cordonSpec(base)); err != nil {
			t.Fatal(err)
		}
		awaitPipeline(t, d1)
		if err := d1.Close(ctx); err != nil {
			t.Fatal(err)
		}
		mismatch := stubAuthority{err: domain.ErrAdmissionConfigurationMismatch}
		d2 := openTemplatedDriver(t, d1.dir, d1.seedRoot, d1.exportRoot, cordon.runsRoot, "template-v2", d1.seeder, cordon, exports, mismatch)
		if _, err := d2.loadIntent(ctx, testInvoke); !errors.Is(err, domain.ErrAdmissionConfigurationMismatch) {
			t.Fatalf("loadIntent(admission mismatch) = %v, want ErrAdmissionConfigurationMismatch", err)
		}
	})
}

func TestVersion1IntentSurvivesTwoSuccessiveUpdatesWithDifferentPromptTemplates(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	cordon := &fakeCordon{}
	exports := newStubExports()
	d1, base := newCordonDriver(t, cordon, &stubGate{}, exports)
	d1.provider = templatedCordonProvider{
		cordonProvider: cordonProvider{testProvider: testProvider{volumes: stubVolumes{volume: testAuthVol}}},
		template:       "template-build-N",
	}
	cordon.launchFn = func(context.Context, CordonLaunch) (CordonEnd, error) {
		return CordonEnd{}, ErrCordonDetached
	}
	if err := startCordoned(t, d1, cordonSpec(base)); err != nil {
		t.Fatal(err)
	}
	awaitPipeline(t, d1)
	if err := d1.Close(ctx); err != nil {
		t.Fatal(err)
	}

	runID := testRunIDFor(testInvoke)
	v2Body, err := os.ReadFile(d1.intentPath(runID))
	if err != nil {
		t.Fatal(err)
	}
	in, err := decodeIntent(v2Body)
	if err != nil {
		t.Fatal(err)
	}
	in.FormatVersion = 0
	in.Spec = asStoredIntentClass(in.Spec)
	v1Body, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(v1Body, []byte(`"format_version"`)) {
		t.Fatal("v1 fixture carries format_version")
	}
	if err := os.WriteFile(d1.intentPath(runID), v1Body, 0o600); err != nil { //nolint:gosec // G703: test intent path under t.TempDir()
		t.Fatal(err)
	}

	d2 := openTemplatedDriver(t, d1.dir, d1.seedRoot, d1.exportRoot, cordon.runsRoot, "template-build-N+1", d1.seeder, cordon, exports, nil)
	report2, err := d2.Reconcile(ctx, nil)
	if err != nil || len(report2.Quarantined) != 0 {
		t.Fatalf("build N+1 Reconcile = %+v, %v; want 0 quarantined", report2, err)
	}
	loaded2, err := d2.loadIntent(ctx, testInvoke)
	if err != nil || loaded2.FormatVersion != 1 {
		t.Fatalf("build N+1 loadIntent = v%d, %v; want v1", loaded2.FormatVersion, err)
	}
	if err := d2.saveIntent(loaded2); err != nil {
		t.Fatalf("build N+1 saveIntent: %v", err)
	}
	if err := d2.Close(ctx); err != nil {
		t.Fatal(err)
	}

	cordon.recoverFn = func(CordonExportRequest) (CordonRecovery, error) {
		return CordonRecovery{
			Outcome: CordonRecoveryExported,
			Export:  cordonExport(t, cordon.runsRoot, runID, base),
		}, nil
	}
	d3 := openTemplatedDriver(t, d1.dir, d1.seedRoot, d1.exportRoot, cordon.runsRoot, "template-build-N+2", d1.seeder, cordon, exports, nil)
	report3, err := d3.Reconcile(ctx, nil)
	if err != nil || len(report3.Quarantined) != 0 {
		t.Fatalf("build N+2 Reconcile = %+v, %v; want 0 quarantined", report3, err)
	}
	loaded3, err := d3.loadIntent(ctx, testInvoke)
	if err != nil || loaded3.FormatVersion != IntentFormatWrite {
		t.Fatalf("build N+2 loadIntent = v%d, %v; want v%d", loaded3.FormatVersion, err, IntentFormatWrite)
	}
	if err := d3.reconcileIntent(ctx, loaded3); err != nil {
		t.Fatalf("build N+2 reconcileIntent: %v", err)
	}
	res, err := d3.Collect(ctx, testInvoke)
	if err != nil || res.Status != exec.StatusCompleted {
		t.Fatalf("build N+2 Collect = %+v, %v; want completed", res, err)
	}
}

func TestPreLaunchTerminalTransitionsRebindAndSurviveTemplateChange(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	t.Run("phaseSeeding with stale build-N binding canceled on build N+1 stays collectable", func(t *testing.T) {
		t.Parallel()
		cordon := &fakeCordon{startedFn: func(string) (bool, error) { return false, nil }}
		exports := newStubExports()
		d1, base := newCordonDriver(t, cordon, &stubGate{}, exports)
		runID := testRunIDFor(testInvoke)
		spec := cordonSpec(base)
		inputs := stageInputs(t, &spec)
		instructions, err := runnerio.VendorInstructionsFromStageInputs(inputs)
		if err != nil {
			t.Fatal(err)
		}
		seeding := intent{
			InvocationID:   testInvoke,
			RunID:          runID,
			Phase:          phaseSeeding,
			Spec:           spec,
			Seed:           d1.seedRoot + "/" + runID,
			Prompt:         "template-v1 prompt",
			PromptDelivery: PromptFileV8,
			Inputs:         durableInputsFrom(inputs),
			Instructions:   instructions,
			RecordedAt:     fixedNow,
			CommitDate:     fixedNow,
		}
		if err := d1.saveIntent(seeding); err != nil {
			t.Fatal(err)
		}
		exports.launchPrompts[testInvoke] = domain.LaunchPromptBinding{
			InvocationID: testInvoke,
			PromptDigest: promptDigest("template-v1 prompt"),
			BoundAt:      fixedNow,
		}

		d2 := openTemplatedDriver(t, d1.dir, d1.seedRoot, d1.exportRoot, cordon.runsRoot, "template-v2", d1.seeder, cordon, exports, nil)
		d2.SetRecoveryLauncher(func(context.Context, domain.RunID, func(context.Context) error) error {
			return ErrTaskCancelled
		})
		report2, err := d2.Reconcile(ctx, nil)
		if err != nil || len(report2.Quarantined) != 0 {
			t.Fatalf("d2.Reconcile = %+v, %v; want 0 quarantined", report2, err)
		}
		res2, err := d2.Collect(ctx, testInvoke)
		if err != nil || res2.Status != exec.StatusCanceled {
			t.Fatalf("d2.Collect = %+v, %v; want canceled", res2, err)
		}
		if err := d2.Close(ctx); err != nil {
			t.Fatal(err)
		}

		d3 := openTemplatedDriver(t, d1.dir, d1.seedRoot, d1.exportRoot, cordon.runsRoot, "template-v3", d1.seeder, cordon, exports, nil)
		report3, err := d3.Reconcile(ctx, nil)
		if err != nil || len(report3.Quarantined) != 0 {
			t.Fatalf("d3.Reconcile = %+v, %v; want 0 quarantined", report3, err)
		}
		res3, err := d3.Collect(ctx, testInvoke)
		if err != nil || res3.Status != exec.StatusCanceled {
			t.Fatalf("d3.Collect = %+v, %v; want canceled", res3, err)
		}
	})

	t.Run("cordoned intent canceled while seeding on build N survives template change on build N+1", func(t *testing.T) {
		t.Parallel()
		cordon := &fakeCordon{startedFn: func(string) (bool, error) { return false, nil }}
		exports := newStubExports()
		d1, base := newCordonDriver(t, cordon, &stubGate{}, exports)
		runID := testRunIDFor(testInvoke)
		spec := cordonSpec(base)
		inputs := stageInputs(t, &spec)
		instructions, err := runnerio.VendorInstructionsFromStageInputs(inputs)
		if err != nil {
			t.Fatal(err)
		}
		d1.provider = templatedCordonProvider{
			cordonProvider: cordonProvider{testProvider: testProvider{volumes: stubVolumes{volume: testAuthVol}}},
			template:       "template-v1",
		}
		seeding := intent{
			InvocationID:   testInvoke,
			RunID:          runID,
			Phase:          phaseSeeding,
			Spec:           spec,
			Seed:           d1.seedRoot + "/" + runID,
			Prompt:         "template-v1\nplaceholder",
			PromptDelivery: PromptFileV8,
			Inputs:         durableInputsFrom(inputs),
			Instructions:   instructions,
			RecordedAt:     fixedNow,
			CommitDate:     fixedNow,
		}
		if err := d1.saveIntent(seeding); err != nil {
			t.Fatal(err)
		}
		d1.SetRecoveryLauncher(func(context.Context, domain.RunID, func(context.Context) error) error {
			return ErrTaskCancelled
		})
		if report, err := d1.Reconcile(ctx, nil); err != nil || len(report.Quarantined) != 0 {
			t.Fatalf("d1.Reconcile = %+v, %v", report, err)
		}
		if err := d1.Close(ctx); err != nil {
			t.Fatal(err)
		}

		d2 := openTemplatedDriver(t, d1.dir, d1.seedRoot, d1.exportRoot, cordon.runsRoot, "template-v2", d1.seeder, cordon, exports, nil)
		report2, err := d2.Reconcile(ctx, nil)
		if err != nil || len(report2.Quarantined) != 0 {
			t.Fatalf("d2.Reconcile = %+v, %v; want 0 quarantined", report2, err)
		}
		res2, err := d2.Collect(ctx, testInvoke)
		if err != nil || res2.Status != exec.StatusCanceled {
			t.Fatalf("d2.Collect = %+v, %v; want canceled", res2, err)
		}
	})

	t.Run("render failure on unstarted phaseRunning returns errRelaunchRefused instead of wedging", func(t *testing.T) {
		t.Parallel()
		cordon := &fakeCordon{startedFn: func(string) (bool, error) { return false, nil }}
		exports := newStubExports()
		d1, base := newCordonDriver(t, cordon, &stubGate{}, exports)
		cordon.launchFn = func(context.Context, CordonLaunch) (CordonEnd, error) {
			return CordonEnd{}, ErrCordonDetached
		}
		if err := startCordoned(t, d1, cordonSpec(base)); err != nil {
			t.Fatal(err)
		}
		awaitPipeline(t, d1)
		if err := d1.Close(ctx); err != nil {
			t.Fatal(err)
		}

		d2 := openTemplatedDriver(t, d1.dir, d1.seedRoot, d1.exportRoot, cordon.runsRoot, "template-v2", d1.seeder, cordon, exports, nil)
		d2.provider = failingRenderCordonProvider{
			cordonProvider: cordonProvider{testProvider: testProvider{volumes: stubVolumes{volume: testAuthVol}}},
			renderErr:      errors.New("prompt template rejected inputs"),
		}
		in, err := d2.loadIntent(ctx, testInvoke)
		if err != nil {
			t.Fatalf("loadIntent: %v", err)
		}
		if err := d2.reconcileIntent(ctx, in); !errors.Is(err, errRelaunchRefused) {
			t.Fatalf("reconcileIntent(render error) = %v, want errRelaunchRefused", err)
		}
	})

	t.Run("crash after recordOutcome before final saveIntent stays collectable on next build", func(t *testing.T) {
		t.Parallel()
		cordon := &fakeCordon{startedFn: func(string) (bool, error) { return false, nil }}
		exports := newStubExports()
		d1, base := newCordonDriver(t, cordon, &stubGate{}, exports)
		runID := testRunIDFor(testInvoke)
		spec := cordonSpec(base)
		inputs := stageInputs(t, &spec)
		instructions, err := runnerio.VendorInstructionsFromStageInputs(inputs)
		if err != nil {
			t.Fatal(err)
		}
		seeding := intent{
			InvocationID:   testInvoke,
			RunID:          runID,
			Phase:          phaseSeeding,
			Spec:           spec,
			Seed:           d1.seedRoot + "/" + runID,
			Prompt:         "template-v1 prompt",
			PromptDelivery: PromptFileV8,
			Inputs:         durableInputsFrom(inputs),
			Instructions:   instructions,
			RecordedAt:     fixedNow,
			CommitDate:     fixedNow,
		}
		if err := d1.saveIntent(seeding); err != nil {
			t.Fatal(err)
		}

		d2 := openTemplatedDriver(t, d1.dir, d1.seedRoot, d1.exportRoot, cordon.runsRoot, "template-v2", d1.seeder, cordon, exports, nil)
		release := holdIntentAfterOutcome(t, d2, exports, runID)
		d2.SetRecoveryLauncher(func(context.Context, domain.RunID, func(context.Context) error) error {
			return ErrTaskCancelled
		})
		_, _ = d2.Reconcile(ctx, nil)
		release()
		if err := d2.Close(ctx); err != nil {
			t.Fatal(err)
		}

		d3 := openTemplatedDriver(t, d1.dir, d1.seedRoot, d1.exportRoot, cordon.runsRoot, "template-v3", d1.seeder, cordon, exports, nil)
		report3, err := d3.Reconcile(ctx, nil)
		if err != nil || len(report3.Quarantined) != 0 {
			t.Fatalf("d3.Reconcile = %+v, %v; want 0 quarantined", report3, err)
		}
		res3, err := d3.Collect(ctx, testInvoke)
		if err != nil || res3.Status != exec.StatusCanceled {
			t.Fatalf("d3.Collect = %+v, %v; want canceled", res3, err)
		}
	})
}

type failingRenderCordonProvider struct {
	cordonProvider
	renderErr error
}

func (p failingRenderCordonProvider) RenderPrompt(ProviderPromptInputs) (string, error) {
	return "", p.renderErr
}
