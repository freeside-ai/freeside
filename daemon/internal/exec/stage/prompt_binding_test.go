package stage

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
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
