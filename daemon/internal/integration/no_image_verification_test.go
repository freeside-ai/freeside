package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

type checkPort struct {
	mu       sync.Mutex
	checks   []engine.CordonedCheck
	exitCode int
	refuse   error

	baseChecks []engine.CordonedCheck
	baseExit   int
	baseRefuse error
}

func (p *checkPort) Check(_ context.Context, check engine.CordonedCheck) (engine.CordonedCheckEnd, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if strings.HasSuffix(check.RunID, "-base") {
		p.baseChecks = append(p.baseChecks, check)
		return engine.CordonedCheckEnd{EndedBy: stage.CordonEndedByExited, ExitCode: p.baseExit}, p.baseRefuse
	}
	if p.refuse != nil {
		return engine.CordonedCheckEnd{}, p.refuse
	}
	p.checks = append(p.checks, check)
	return engine.CordonedCheckEnd{EndedBy: stage.CordonEndedByExited, ExitCode: p.exitCode}, nil
}

func (p *checkPort) RecoverCheck(context.Context, string) (engine.CordonedCheckEnd, error) {
	return engine.CordonedCheckEnd{}, stage.ErrCordonNoRun
}

func (p *checkPort) ReleaseFinished(context.Context, []string) {}

func (p *checkPort) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.checks)
}

func newNoImageHarness(t *testing.T, recipe []byte) (*productionPublicationHarness, *checkPort) {
	t.Helper()
	return newNoImageHarnessOn(t, recipe, domain.DaemonHostID)
}

func newNoImageHarnessOn(
	t *testing.T, recipe []byte, host domain.ExecutionHostID,
) (*productionPublicationHarness, *checkPort) {
	t.Helper()
	files := productionBaseManifests()
	files[verify.DefaultRecipePath] = string(recipe)
	p := newProductionPublicationHarnessFromBase(t, newPublicationHarnessWithBaseFiles(t, recipe, files), "", nil, nil, nil)
	cordon := fake.RunnerBackend{
		BackendName: string(domain.BackendCordonedHostProcess),
		Caps:        exec.NewCapabilitySet(domain.CordonedCapabilities()...),
	}
	proof, err := domain.NewBackendConformance(domain.BackendConformanceInput{
		Backend: domain.BackendCordonedHostProcess, Outcome: domain.ConformancePassed,
		ConfigurationDigest: cordon.ConfigurationDigest(), Capabilities: domain.CordonedCapabilities(),
		ProvedAt: fakePublicationTime,
	})
	if err != nil {
		t.Fatal(err)
	}
	cordoned := []engine.Option{
		engine.WithCordonedWriters(map[domain.ExecutionHostID]exec.ConfigurationBoundBackend{domain.DaemonHostID: cordon}),
	}
	if host != domain.DaemonHostID {
		account := "runner"
		if err := p.store.Write(p.ctx, func(tx *store.WriteTx) error {
			return tx.AddExecutionHost(p.ctx, domain.ExecutionHost{
				ID: host, Name: string(host), RunAccount: domain.HostRunAccount{Name: &account},
				Reach:      &domain.HostReach{Address: string(host) + ".local", HostKey: "ssh-ed25519 AAAA"},
				Conditions: []domain.HostObservedCondition{},
			})
		}); err != nil {
			t.Fatal(err)
		}
		cordoned = []engine.Option{
			engine.WithHostConfigurations(func(
				on domain.ExecutionHostID, class domain.RunnerBackendClass,
			) domain.Digest {
				if on != host || class != domain.BackendCordonedHostProcess {
					return ""
				}
				return cordon.ConfigurationDigest()
			}),
			engine.WithNamedHosts([]domain.ExecutionHostID{host}),
		}
	}
	if err := p.store.WriteInternal(p.ctx, func(tx *store.InternalTx) error {
		_, err := tx.RecordBackendConformance(p.ctx, host, proof)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	port := &checkPort{}
	p.checks = port
	p.engineOptions = append(p.engineOptions, cordoned...)
	p.engineOptions = append(p.engineOptions,
		engine.WithProjectAuthority(engine.FixedProjectAuthority(engine.ProjectAuthority{
			Repo: fakePublicationRepo, RepositoryID: p.profile.RepositoryID, BaseRef: "main",
			RecipeBinding: &domain.RecipeBinding{
				Repository: fakePublicationRepo, RepositoryID: p.profile.RepositoryID,
				CommitSHA: p.baseSHA, RecipeDigest: p.recipeD,
			},
		})),
		engine.WithCordonedChecks(engine.CordonedCheckPorts{host: port}),
	)
	p.workflow = p.newEngine(t, productionCrashSeams{}, true)
	return p, port
}

func (p *productionPublicationHarness) verificationRuns() int {
	if p.checks == nil {
		return p.room.runs
	}
	return p.room.runs + p.checks.count()
}

func assertNoImageRoom(t *testing.T, p *productionPublicationHarness) {
	t.Helper()
	if p.room.runs != 0 || p.room.reads != 0 {
		t.Fatalf("a no-image run used the image room: %d runs, %d recipe reads", p.room.runs, p.room.reads)
	}
}

func TestNoImageRunVerifiesEveryCommandAsACheck(t *testing.T) {
	t.Parallel()
	p, port := newNoImageHarness(t, mixedRecipe)
	p.publishReady(t)
	assertNoImageRoom(t, p)
	if port.count() != 2 {
		t.Fatalf("ran %d checks, want one per command", port.count())
	}
	report := readyReport(t, p)
	if len(report.Steps) != 2 ||
		!slices.Equal([]verify.ExecutionClass{report.Steps[0].Room, report.Steps[1].Room},
			[]verify.ExecutionClass{verify.ClassProjectImage, verify.ClassMacOSHost}) {
		t.Fatalf("report steps = %+v", report.Steps)
	}
	for i, step := range report.Steps {
		if step.IsolationClass != domain.BackendCordonedHostProcess || step.ExecutionHostID != domain.DaemonHostID {
			t.Fatalf("step %d placed at %s on %s, want the daemon host's cordon", i, step.IsolationClass, step.ExecutionHostID)
		}
	}
}

func TestNoImageRunVerifiesOnANamedHost(t *testing.T) {
	t.Parallel()
	const host = domain.ExecutionHostID("studio")
	p, port := newNoImageHarnessOn(t, mixedRecipe, host)
	p.startAndRecordExport(t)
	port.refuse = fmt.Errorf("prove the host before the check: %w",
		errors.Join(engine.ErrCordonNotConformant, store.ErrBackendNotConformant))
	result, err := p.reconcileLanes()
	if err != nil || result.ReadyItemsCreated != 0 || result.BlockedItemsCreated != 0 {
		t.Fatalf("a refused check's cycle = %#v, %v; want no verdict and no error", result, err)
	}
	port.refuse = nil
	p.workflow = p.newEngine(t, productionCrashSeams{}, true)
	if result, err = p.reconcileLanes(); err != nil || result.ReadyItemsCreated != 1 {
		t.Fatalf("the next attempt's cycle = %#v, %v", result, err)
	}
	assertNoImageRoom(t, p)
	report := readyReport(t, p)
	if len(report.Steps) != 2 {
		t.Fatalf("report steps = %+v, want two", report.Steps)
	}
	for i, step := range report.Steps {
		if step.IsolationClass != domain.BackendCordonedHostProcess || step.ExecutionHostID != host {
			t.Fatalf("step %d placed at %s on %s, want the cordon on %s", i, step.IsolationClass, step.ExecutionHostID, host)
		}
	}
}

func TestNoImageFailedCheckBlocksPublication(t *testing.T) {
	t.Parallel()
	p, port := newNoImageHarness(t, mixedRecipe)
	port.exitCode = 1
	p.startAndRecordExport(t)
	result, err := p.reconcileLanes()
	if err != nil || result.BlockedItemsCreated != 1 || result.ReadyItemsCreated != 0 {
		t.Fatalf("failed cycle = %#v, %v", result, err)
	}
	blocked, err := p.attention.GetAttentionItem(p.ctx, domain.ProductionBlockedItemID(p.runID))
	if err != nil {
		t.Fatal(err)
	}
	if blocked.Item.PublishBlock == nil || blocked.Item.PublishBlock.TrustRule == nil ||
		*blocked.Item.PublishBlock.TrustRule != domain.TrustRuleVerificationFailed {
		t.Fatalf("blocked item = %#v", blocked.Item)
	}
	assertNoImageRoom(t, p)
	if port.count() == 0 {
		t.Fatal("no check ran")
	}
}

func TestNoImageRemediationRoundVerifiesAsChecks(t *testing.T) {
	t.Parallel()
	p, _ := newNoImageHarness(t, []byte(`{"commands":[["/usr/bin/true"]],"capture":"none"}`))
	testProductionAdjudicatedRemediation(t, p, false, false)
	assertNoImageRoom(t, p)
}

func TestNoImageReentryVerifiesAsChecks(t *testing.T) {
	t.Parallel()
	p, port := newNoImageHarness(t, mixedRecipe)
	p.publishReady(t)
	head := p.pushToPullRequest(t, "FOLLOWUP.md", "pushed after readiness\n")
	superseded, started := p.invalidateReady(t, domain.ReadinessInvalidation{
		Reason: domain.ReadinessInvalidationHeadChanged, Bound: p.replay.HeadSHA, Observed: head,
	})
	if !started {
		t.Fatal("a head change started no re-entry")
	}
	p.scriptCleanReview(2, p.baseSHA, head)
	result, err := p.reconcileLanes()
	if err != nil || result.ReadyItemsCreated != 1 {
		t.Fatalf("re-entry result = %#v, %v", result, err)
	}
	p.assertReentered(t, superseded, 2, p.baseSHA, head)
	assertNoImageRoom(t, p)
	if port.count() != 4 {
		t.Fatalf("ran %d checks, want two per verified head", port.count())
	}
}

func TestNoImageHistoryCommandFailsVerification(t *testing.T) {
	t.Parallel()
	recipe := []byte(`{"commands":[{"argv":["/usr/bin/git","log"],"room":"project_image","history":true}],"capture":"none"}`)
	p, port := newNoImageHarness(t, recipe)
	p.startAndRecordExport(t)
	result, err := p.reconcileLanes()
	if err != nil || result.BlockedItemsCreated != 1 || result.ReadyItemsCreated != 0 {
		t.Fatalf("refused cycle = %#v, %v", result, err)
	}
	blocked, text := p.blockedEvidenceText(t, domain.ProductionBlockedItemID(p.runID))
	if blocked.PublishBlock == nil || blocked.PublishBlock.TrustRule == nil ||
		*blocked.PublishBlock.TrustRule != domain.TrustRuleVerificationFailed {
		t.Fatalf("blocked item = %#v", blocked)
	}
	if !strings.HasPrefix(text, "History refused: recipe command \"/usr/bin/git\" asks for git history") ||
		!strings.Contains(text, p.replay.HeadSHA) {
		t.Fatalf("evidence does not name the command and the cause:\n%s", text)
	}
	assertNoImageRoom(t, p)
	if port.count() != 0 {
		t.Fatalf("a refused recipe ran %d checks", port.count())
	}
}

func TestNoImageStoredSettingsReachAVerdict(t *testing.T) {
	t.Parallel()
	p, port := newNoImageHarness(t, mixedRecipe)
	sections := map[domain.ProjectSettingsSection]string{
		domain.ProjectSectionRepository: fmt.Sprintf(`{"repo":%q,"repository_id":%d,"base_ref":"main"}`,
			fakePublicationRepo, p.profile.RepositoryID),
		domain.ProjectSectionAllowedPaths:   `["README.md"]`,
		domain.ProjectSectionApprovedRecipe: fmt.Sprintf("%q", p.recipeD),
		domain.ProjectSectionRecipeBinding: fmt.Sprintf(
			`{"repository":%q,"repository_id":%d,"commit_sha":%q,"recipe_digest":%q}`,
			fakePublicationRepo, p.profile.RepositoryID, p.baseSHA, p.recipeD),
	}
	if err := p.store.Write(p.ctx, func(tx *store.WriteTx) error {
		for _, section := range domain.AllProjectSettingsSections {
			if value, ok := sections[section]; ok {
				if _, err := tx.AppendProjectSettingsRevision(p.ctx, domain.ProjectSettingsInput{
					ProjectID: p.projectID, Section: section, Value: json.RawMessage(value), SetBy: "cli:operator",
				}, fakePublicationTime); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	p.engineOptions = append(p.engineOptions, engine.WithProjectAuthority(func(
		ctx context.Context, tx *store.ReadTx, project domain.ProjectID,
	) (engine.ProjectAuthority, error) {
		authority, err := daemoncompose.StoredProjectAuthority(ctx, tx, project)
		authority.SettingsRevision = 0
		return authority, err
	}))
	p.workflow = p.newEngine(t, productionCrashSeams{}, true)
	p.publishReady(t)
	assertNoImageRoom(t, p)
	if port.count() != 2 {
		t.Fatalf("ran %d checks, want one per command", port.count())
	}
	var admission domain.ExecutionAdmission
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		var err error
		admission, err = tx.GetExecutionAdmissionRecord(p.ctx, p.invocation)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if admission.RecipeBinding == nil || admission.RecipeBinding.CommitSHA != p.baseSHA ||
		admission.Backend != string(domain.BackendCordonedHostProcess) {
		t.Fatalf("writer admission = %+v, want the cordon under the stored recipe binding", admission)
	}
}
