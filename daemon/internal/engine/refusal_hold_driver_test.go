package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/claude"
	execfake "github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestRefusedStartedAttemptKeepsOneHold(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		cordoned bool
		refusal  error
	}{
		"a check that keeps refusing": {cordoned: false, refusal: store.ErrBackendNotConformant},
		"a refused relaunch":          {cordoned: true, refusal: domain.ErrAdmissionConfigurationMismatch},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFailedImplementationFixture(t, execfake.OutcomeFail, "unused")
			driver, authority := startedWithoutSession(t, f.attempt.InvocationID, test.cordoned)
			authority.refuse(fmt.Errorf("authenticate start: %w", test.refusal))
			engine := f.newEngine(t, driver)
			deadline := time.Now().Add(30 * time.Second)
			pass := func(engine *Engine) (domain.RunHoldObservation, bool) {
				t.Helper()
				if time.Now().After(deadline) {
					t.Fatal("the attempt didn't get there in time")
				}
				accepted, err := engine.acceptProductionAttempt(t.Context(), f.run, f.attempt)
				if err != nil || accepted {
					t.Fatalf("pass = accepted %t, %v; want false, nil", accepted, err)
				}
				return f.runHold(t)
			}

			hold, found := pass(engine)
			for !found {
				hold, found = pass(engine)
			}
			if hold.Reason != domain.HoldBackendNotConformant {
				t.Fatalf("hold = %+v, want %s", hold, domain.HoldBackendNotConformant)
			}
			held := func(engine *Engine) {
				t.Helper()
				got, found := pass(engine)
				if !found || got.Reason != hold.Reason || !got.FirstObservedAt.Equal(hold.FirstObservedAt) {
					t.Fatalf("hold = %+v (found %t), want the one first observed at %s",
						got, found, hold.FirstObservedAt)
				}
			}
			for asked := authority.refusals(); authority.refusals() < asked+3; {
				held(engine)
			}

			if notices := openHeldWorkNotices(t, f.store); len(notices) != 0 {
				t.Fatalf("notices = %+v before %s", notices, heldWorkNoticeAfter)
			}
			hold.FirstObservedAt = backdateRunHold(t, f.store, f.run.ID, heldWorkNoticeAfter+time.Minute)
			engine = f.newEngine(t, driver)
			for asked := authority.refusals(); authority.refusals() < asked+3; {
				held(engine)
			}
			if notices := openHeldWorkNotices(t, f.store); len(notices) != 1 {
				t.Fatalf("notices = %+v, want one", notices)
			}

			authority.refuse(nil)
			for found := true; found; {
				_, found = pass(engine)
			}
		})
	}
}

func startedWithoutSession(
	t *testing.T, id domain.InvocationID, cordoned bool,
) (exec.StageDriver, *refusalHoldAuthority) {
	t.Helper()
	root := t.TempDir()
	spec, materializer := refusalHoldStart(t, id, cordoned)
	open := func(gate *refusalHoldGate, authority *refusalHoldAuthority) exec.StageDriver {
		t.Helper()
		lifetime, stop := context.WithCancel(context.WithoutCancel(t.Context()))
		cfg := claude.StageConfig(claude.Config{
			Lifetime: lifetime, Dir: filepath.Join(root, "driver"),
			SeedRoot: filepath.Join(root, "seeds"), ExportRoot: root,
			Gate: gate, Seeder: refusalHoldSeeder{},
			Cordons:        map[domain.ExecutionHostID]stage.CordonGate{domain.DaemonHostID: refusalHoldCordon{gate: gate}},
			CordonRunsRoot: filepath.Join(root, "runs"),
			Exports:        refusalHoldRecords{}, ImportStarts: refusalHoldRecords{}, LaunchPrompts: refusalHoldRecords{}, Outcomes: refusalHoldRecords{},
			Authority: authority, Artifacts: struct{ stage.Artifacts }{}, Volumes: refusalHoldVolumes{},
			Now: time.Now,
		})
		cfg.WardLauncher = gate
		driver, err := stage.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			stop()
			close(gate.stopped)
			if err := driver.Close(context.Background()); err != nil {
				t.Errorf("close driver: %v", err)
			}
		})
		materializing, err := exec.NewMaterializingStageDriver(materializer, driver)
		if err != nil {
			t.Fatal(err)
		}
		return materializing
	}
	first := newRefusalHoldGate()
	if err := open(first, &refusalHoldAuthority{}).Start(t.Context(), id, spec); err != nil {
		t.Fatalf("start: %v", err)
	}
	select {
	case <-first.launched:
	case <-time.After(30 * time.Second):
		t.Fatal("the first driver handed nothing over")
	}
	authority := &refusalHoldAuthority{collects: cordoned}
	return open(newRefusalHoldGate(), authority), authority
}

func refusalHoldStart(t *testing.T, id domain.InvocationID, cordoned bool) (exec.StartSpec, *exec.Materializer) {
	t.Helper()
	blobs := refusalHoldBlobs{}
	put := func(body string) domain.Digest {
		digest := domain.Digest(contentaddr.Sum([]byte(body)))
		blobs[digest] = []byte(body)
		return digest
	}
	instructions := put("# Host instructions\n")
	snapshot, err := domain.NewStageInputSnapshot(domain.StageInputSnapshotInput{
		InputDigest:         put("input"),
		SpecificationDigest: put("# Work item\n"),
		PromptPackageDigest: put("You are the implementer.\n"),
		PolicyDigest:        put(`[{"key":"paths","value":"**"}]`),
		VendorInstructions: &domain.VendorInstructionSnapshot{
			Vendor: domain.AgentVendorClaude, Delivery: domain.VendorInstructionDeliveryAppendFile, Digest: &instructions,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	spec := exec.StartSpec{
		BackendClass: domain.BackendFreshVMReadOnlyVolumeHandoff,
		RunID:        "run-refused", StageID: "stage-refused", AttemptID: "attempt-refused",
		InputDigest: snapshot.InputDigest, SpecDigest: snapshot.SpecificationDigest, PolicyDigest: snapshot.PolicyDigest,
		StageInputs: &snapshot,
		Base: domain.BaseRevision{
			Repo: "freeside-scenario/widgets", RepositoryID: 1, BaseRef: "main", BaseSHA: strings.Repeat("a", 40),
		},
		Workspace:      claude.WorkspaceFor(id),
		ImageRef:       new("example.invalid/agent@sha256:" + domain.ImageRef(strings.Repeat("1", 64))),
		CredentialMode: domain.CredentialSubscriptionContained, EgressProfile: domain.EgressProviderOnly,
		AuthIdentityID: "auth-1", AdmissionID: put("admission"),
	}
	if cordoned {
		spec.BackendClass, spec.EgressProfile = domain.BackendCordonedHostProcess, domain.EgressHostOpen
		spec.ExecutionHostID = domain.DaemonHostID
	}
	materializer, err := exec.NewMaterializer(blobs, exec.MaterializerOptions{MaxInputBytes: 1 << 20, MaxTotalBytes: 4 << 20})
	if err != nil {
		t.Fatal(err)
	}
	return spec, materializer
}

type refusalHoldBlobs map[domain.Digest][]byte

func (b refusalHoldBlobs) OpenContext(_ context.Context, digest domain.Digest) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(b[digest])), nil
}

type refusalHoldAuthority struct {
	stage.AdmissionAuthority
	collects bool

	mu      sync.Mutex
	refusal error
	refused int
}

func (a *refusalHoldAuthority) refuse(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.refusal = err
}

func (a *refusalHoldAuthority) refusals() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.refused
}

func (*refusalHoldAuthority) AuthenticateAdmission(context.Context, domain.InvocationID, exec.StartSpec) error {
	return nil
}

func (a *refusalHoldAuthority) AuthenticateStart(context.Context, domain.InvocationID, exec.StartSpec) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.refusal != nil {
		a.refused++
	}
	return a.refusal
}

func (a *refusalHoldAuthority) AuthenticateCollect(
	ctx context.Context, id domain.InvocationID, spec exec.StartSpec,
) error {
	if a.collects {
		return nil
	}
	return a.AuthenticateStart(ctx, id, spec)
}

func (*refusalHoldAuthority) ProtectedPatterns(context.Context, domain.InvocationID, exec.StartSpec) ([]string, error) {
	return nil, nil
}

type refusalHoldGate struct {
	stage.Gate
	launched chan struct{}
	once     sync.Once
	stopped  chan struct{}
}

func newRefusalHoldGate() *refusalHoldGate {
	return &refusalHoldGate{launched: make(chan struct{}), stopped: make(chan struct{})}
}

func (g *refusalHoldGate) park() {
	g.once.Do(func() { close(g.launched) })
	<-g.stopped
}

func (g *refusalHoldGate) Handoff(context.Context, runnerio.HandoffSpec) (*runnerio.HandoffResult, error) {
	g.park()
	return nil, errors.New("the gate stopped")
}

func (*refusalHoldGate) HandoffStarted(context.Context, string) (bool, error) { return true, nil }

func (*refusalHoldGate) Recover(context.Context, string, runnerio.HandoffSpec) (*runnerio.RecoveryResult, error) {
	return nil, errors.New("the gate can't see the run yet")
}

func (*refusalHoldGate) RequestCancellation(context.Context, string) error { return nil }

func (*refusalHoldGate) ReleaseFinishedHandoffs(context.Context, []string) {}

func (*refusalHoldGate) ReadLiveTranscript(context.Context, string, int64, int) ([]byte, error) {
	return nil, runnerio.ErrNoLiveWriter
}

type refusalHoldCordon struct {
	stage.CordonGate
	gate *refusalHoldGate
}

func (refusalHoldCordon) PreJob(context.Context, domain.InvocationID) error { return nil }

func (c refusalHoldCordon) Launch(context.Context, stage.CordonLaunch) (stage.CordonEnd, error) {
	c.gate.park()
	return stage.CordonEnd{}, stage.ErrCordonDetached
}

func (refusalHoldCordon) Started(context.Context, string) (bool, error) { return false, nil }

func (refusalHoldCordon) RequestCancellation(context.Context, string) error { return nil }

func (refusalHoldCordon) ReleaseFinished(context.Context, []string) {}

type refusalHoldSeeder struct{ stage.Seeder }

func (refusalHoldSeeder) FetchBaseWorktree(context.Context, string, string, string, string) error {
	return nil
}

type refusalHoldVolumes struct{}

func (refusalHoldVolumes) AuthStoreVolume(context.Context, domain.AuthIdentityID, domain.InvocationID) (string, error) {
	return "auth-volume", nil
}

type refusalHoldRecords struct {
	stage.ExportRecorder
	stage.ImportStartRecorder
	stage.LaunchPromptRecorder
	stage.OutcomeRecorder
}

func (refusalHoldRecords) RecordLaunchPromptBinding(context.Context, domain.LaunchPromptBinding) error {
	return nil
}

func (refusalHoldRecords) ReplaceLaunchPromptBinding(context.Context, domain.LaunchPromptBinding) error {
	return nil
}

func (refusalHoldRecords) LookupLaunchPromptBinding(
	context.Context, domain.InvocationID,
) (domain.LaunchPromptBinding, bool, error) {
	return domain.LaunchPromptBinding{}, false, nil
}

func (refusalHoldRecords) LookupExecutionExport(
	context.Context, domain.InvocationID,
) (domain.ExecutionExport, bool, error) {
	return domain.ExecutionExport{}, false, nil
}

func (refusalHoldRecords) RecordExecutionOutcome(context.Context, domain.ExecutionOutcome) error {
	return nil
}

func (refusalHoldRecords) LookupExecutionOutcome(
	context.Context, domain.InvocationID,
) (domain.ExecutionOutcome, bool, error) {
	return domain.ExecutionOutcome{}, false, nil
}

func (refusalHoldRecords) LookupExecutionOutcomeRecord(
	context.Context, domain.InvocationID,
) (domain.ExecutionOutcome, bool, error) {
	return domain.ExecutionOutcome{}, false, nil
}
