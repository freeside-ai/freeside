package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

type reservationProbingPort struct {
	*checkPort
	p    *productionPublicationHarness
	mu   sync.Mutex
	held []int
}

func (r *reservationProbingPort) Check(ctx context.Context, check engine.CordonedCheck) (engine.CordonedCheckEnd, error) {
	var open []domain.LaunchReservation
	if err := r.p.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		open, err = tx.ListOpenVerificationReservations(ctx)
		return err
	}); err != nil {
		return engine.CordonedCheckEnd{}, err
	}
	r.mu.Lock()
	r.held = append(r.held, len(open))
	r.mu.Unlock()
	return r.checkPort.Check(ctx, check)
}

type movedProject struct {
	mode                *domain.ExecutionMode
	slots               bool
	readmeOnlyCandidate bool
}

func newMovedProjectHarness(
	t *testing.T, recipe []byte, project movedProject,
) (*productionPublicationHarness, *reservationProbingPort, *recordingImageBuilder) {
	t.Helper()
	files := map[string]string{
		"package.json": rebuildBasePackageJSON, "package-lock.json": rebuildBasePackageLock,
		verify.DefaultRecipePath: string(recipe),
	}
	keys := []domain.PolicyKey{{
		Key: domain.RegistrySetPolicyKey, Value: rebuildDeclaredSet,
		Provenance: domain.KeyProvenance{
			Source: domain.ProvenanceOverride,
			Digest: submissionDigest("run-production-publication", "registry-set-source"),
		},
	}}
	candidate := rebuildCandidate("registry.npmjs.org")
	if project.readmeOnlyCandidate {
		candidate = nil
	}
	p := newProductionPublicationHarnessFromBase(t, newPublicationHarnessWithBaseFiles(t, recipe, files),
		"", keys, nil, candidate)
	builder := &recordingImageBuilder{p: p}
	p.rebuiltImages = map[domain.Digest]bool{}
	p.rebuild = &engine.ProjectImageRebuild{
		Builder: builder,
		Inputs:  projectimage.BuildInputs{BaseBuildRef: "freeside-agent-claude:local"},
	}
	p.budgetMemory(t, 64*1024)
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
	if err := p.store.WriteInternal(p.ctx, func(tx *store.InternalTx) error {
		_, err := tx.RecordBackendConformance(p.ctx, domain.DaemonHostID, proof)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	port := &reservationProbingPort{checkPort: &checkPort{}, p: p}
	p.checks = port.checkPort
	p.engineOptions = append(p.engineOptions,
		engine.WithCordonedWriters(map[domain.ExecutionHostID]exec.ConfigurationBoundBackend{domain.DaemonHostID: cordon}),
		engine.WithProjectAuthority(engine.FixedProjectAuthority(engine.ProjectAuthority{
			Repo: fakePublicationRepo, RepositoryID: p.profile.RepositoryID, BaseRef: "main",
			ExecutionMode: project.mode, SlotVerification: project.slots, MovedToCordoned: true,
		})),
		engine.WithCordonedChecks(engine.CordonedCheckPorts{domain.DaemonHostID: port}),
	)
	p.workflow = p.newEngine(t, productionCrashSeams{}, true)
	return p, port, builder
}

func assertNoWardVerification(t *testing.T, p *productionPublicationHarness, port *reservationProbingPort, builder *recordingImageBuilder) {
	t.Helper()
	if len(p.room.sizes) != 0 || p.room.reads != 0 || p.room.runs != 0 {
		t.Fatalf("a moved cordoned-mode run used the ward: %d rooms built, %d recipe reads, %d runs",
			len(p.room.sizes), p.room.reads, p.room.runs)
	}
	if len(builder.requests) != 0 {
		t.Fatalf("a moved cordoned-mode run started the image builder %d times", len(builder.requests))
	}
	port.mu.Lock()
	defer port.mu.Unlock()
	for i, held := range port.held {
		if held != 0 {
			t.Fatalf("check %d ran while %d verification reservations were open, want none", i, held)
		}
	}
	var (
		open         []domain.CordonedCheckAdmission
		reservations []domain.LaunchReservation
	)
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		var err error
		if open, err = tx.ListOpenCordonedChecks(p.ctx); err != nil {
			return err
		}
		reservations, err = tx.ListOpenVerificationReservations(p.ctx)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(open) != 0 || len(reservations) != 0 {
		t.Fatalf("verification left places held: checks %+v, reservations %+v", open, reservations)
	}
}

func assertStepsPlaced(t *testing.T, report verify.Report, want ...domain.RunnerBackendClass) {
	t.Helper()
	if len(report.Steps) != len(want) {
		t.Fatalf("report steps = %+v, want %d", report.Steps, len(want))
	}
	for i, step := range report.Steps {
		if step.IsolationClass != want[i] || step.ExecutionHostID != domain.DaemonHostID {
			t.Fatalf("step %d placed at %s on %s, want %s on the daemon's host",
				i, step.IsolationClass, step.ExecutionHostID, want[i])
		}
	}
}

func blockedReport(t *testing.T, p *productionPublicationHarness) verify.Report {
	t.Helper()
	blocked, err := p.attention.GetAttentionItem(p.ctx, domain.ProductionBlockedItemID(p.runID))
	if err != nil {
		t.Fatal(err)
	}
	for _, evidence := range blocked.Item.EvidenceSnapshot {
		reader, err := p.blobs.Open(evidence.Digest)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(reader)
		_ = reader.Close()
		if err != nil {
			t.Fatal(err)
		}
		if report, err := verify.ParseReport(raw); err == nil {
			return report
		}
	}
	t.Fatal("blocked item carries no verification report")
	return verify.Report{}
}

func TestMovedCordonedModeVerifiesEveryCommandAsACheck(t *testing.T) {
	t.Parallel()
	p, port, builder := newMovedProjectHarness(t, mixedRecipe, movedProject{})
	p.publishReady(t)
	assertNoWardVerification(t, p, port, builder)
	if port.count() != 2 {
		t.Fatalf("ran %d checks, want one per command", port.count())
	}
	assertStepsPlaced(t, readyReport(t, p), domain.BackendCordonedHostProcess, domain.BackendCordonedHostProcess)
}

func TestMovedCordonedModeFailedCheckNamesTheCommand(t *testing.T) {
	t.Parallel()
	recipe := []byte(`{"commands":[["/usr/bin/make","image-only"]],"capture":"none"}`)
	p, port, builder := newMovedProjectHarness(t, recipe, movedProject{})
	port.exitCode = 1
	p.startAndRecordExport(t)
	result, err := p.reconcileLanes()
	if err != nil || result.BlockedItemsCreated != 1 || result.ReadyItemsCreated != 0 {
		t.Fatalf("failed cycle = %#v, %v", result, err)
	}
	assertNoWardVerification(t, p, port, builder)
	report := blockedReport(t, p)
	if report.Outcome != verify.OutcomeFailed || len(report.Steps) != 1 ||
		!slices.Equal(report.Steps[0].Argv, []string{"/usr/bin/make", "image-only"}) || report.Steps[0].ExitCode != 1 ||
		report.Steps[0].IsolationClass != domain.BackendCordonedHostProcess {
		t.Fatalf("report = %+v, want the failed check named", report)
	}
}

func TestMovedCordonedModeSlotSettingSendsOnlyMacOSHostCommandsToSlots(t *testing.T) {
	t.Parallel()
	p, port, builder := newMovedProjectHarness(t, mixedRecipe, movedProject{slots: true})
	host := newHostExecutor(t, p)
	p.publishReady(t)
	assertNoWardVerification(t, p, port, builder)
	if port.count() != 1 || host.room.runs != 1 {
		t.Fatalf("ran %d checks and %d slot commands, want one of each", port.count(), host.room.runs)
	}
	assertStepsPlaced(t, readyReport(t, p),
		domain.BackendCordonedHostProcess, domain.BackendCredentialFreeHostVerification)
}

func TestMovedWardModeVerifiesInTheWardRoom(t *testing.T) {
	t.Parallel()
	p, port, builder := newMovedProjectHarness(t, []byte(`{"commands":[["/usr/bin/true"]],"capture":"none"}`),
		movedProject{mode: new(domain.ExecutionModeWard)})
	p.publishReady(t)
	if port.count() != 0 || p.room.runs != 1 || len(builder.requests) != 1 {
		t.Fatalf("ran %d checks, %d ward commands, %d image builds; want the ward path with its rebuild",
			port.count(), p.room.runs, len(builder.requests))
	}
}

func TestMovedCordonedModeHistoryCommandIsRefused(t *testing.T) {
	t.Parallel()
	recipe := []byte(`{"commands":[{"argv":["/usr/bin/git","log"],"room":"project_image","history":true}],"capture":"none"}`)
	p, port, builder := newMovedProjectHarness(t, recipe, movedProject{})
	p.startAndRecordExport(t)
	result, err := p.reconcileLanes()
	if err != nil || result.BlockedItemsCreated != 1 || result.ReadyItemsCreated != 0 {
		t.Fatalf("refused cycle = %#v, %v", result, err)
	}
	_, text := p.blockedEvidenceText(t, domain.ProductionBlockedItemID(p.runID))
	if !strings.HasPrefix(text, `History refused: recipe command "/usr/bin/git" asks for git history, which a check launch can't give`) ||
		!strings.Contains(text, `Remove "history" from the command`) ||
		strings.Contains(text, "freesided task-execution-mode") || strings.Contains(text, "give the project a project image") {
		t.Fatalf("evidence does not give the image project's cause and remedy:\n%s", text)
	}
	assertNoWardVerification(t, p, port, builder)
	if port.count() != 0 {
		t.Fatalf("a refused recipe ran %d checks", port.count())
	}
}

func TestMovedCordonedModeRemediationRoundVerifiesAsChecks(t *testing.T) {
	t.Parallel()
	p, port, builder := newMovedProjectHarness(t, []byte(`{"commands":[["/usr/bin/true"]],"capture":"none"}`),
		movedProject{readmeOnlyCandidate: true})
	testProductionAdjudicatedRemediation(t, p, false, false)
	assertNoWardVerification(t, p, port, builder)
	if port.count() < 2 {
		t.Fatalf("ran %d checks, want one for each verified head", port.count())
	}
}

func TestMovedCordonedModeReentryVerifiesAsChecks(t *testing.T) {
	t.Parallel()
	p, port, builder := newMovedProjectHarness(t, mixedRecipe, movedProject{})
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
	assertNoWardVerification(t, p, port, builder)
	if port.count() != 4 {
		t.Fatalf("ran %d checks, want two per verified head", port.count())
	}
}

func TestMovedCordonedModeHandBackHeadVerifiesAsChecks(t *testing.T) {
	t.Parallel()
	p, port, builder := newMovedProjectHarness(t, mixedRecipe, movedProject{})
	driver := p.configureAdjudicator(t)
	first := p.publishReady(t)
	maintainer := externalMaintainer()
	p.listExternalReviewers(t, maintainer)
	head := p.pushToPullRequest(t, "REWORK.md", "the lander's rework\n")
	comment, started := p.handBack(t, first, 1, maintainer, head, p.baseSHA, "the rebase broke the build")
	if !started {
		t.Fatal("a hand-back comment on the adopted head started no cycle")
	}
	p.scriptCleanReview(2, p.baseSHA, head)
	scriptAdjudication(t, driver, declineVerdict(comment.ID))
	result, err := p.reconcileLanes()
	if err != nil || result.ReadyItemsCreated != 1 || result.BlockedItemsCreated != 0 {
		t.Fatalf("hand-back cycle result = %#v, %v", result, err)
	}
	assertNoWardVerification(t, p, port, builder)
	if port.count() != 4 {
		t.Fatalf("ran %d checks, want two per verified head", port.count())
	}
	assertStepsPlaced(t, readyReport(t, p), domain.BackendCordonedHostProcess, domain.BackendCordonedHostProcess)
}

func storeImageProjectAuthority(t *testing.T, p *productionPublicationHarness, moved bool) *[]domain.RunnerBackendClass {
	t.Helper()
	sections := map[domain.ProjectSettingsSection]string{
		domain.ProjectSectionRepository: fmt.Sprintf(`{"repo":%q,"repository_id":%d,"base_ref":"main"}`,
			fakePublicationRepo, p.profile.RepositoryID),
		domain.ProjectSectionAllowedPaths:   `["package.json","package-lock.json","README.md"]`,
		domain.ProjectSectionApprovedRecipe: fmt.Sprintf("%q", p.recipeD),
		domain.ProjectSectionAgentImage:     fmt.Sprintf("%q", p.image.ImageRef),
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
	if moved {
		at := fakePublicationTime.Add(-time.Hour)
		if err := p.store.WriteInternal(p.ctx, func(tx *store.InternalTx) error {
			return tx.RecordProjectCordonedMode(p.ctx, domain.ProjectCordonedMode{ProjectID: p.projectID, MovedAt: &at})
		}); err != nil {
			t.Fatal(err)
		}
	}
	reviewClasses := &[]domain.RunnerBackendClass{}
	var mu sync.Mutex
	p.reviewAdmission = func(
		ctx context.Context, role domain.RoleName, runID domain.RunID,
		id domain.InvocationID, class domain.RunnerBackendClass, at time.Time,
	) (domain.ReviewAdmission, error) {
		mu.Lock()
		*reviewClasses = append(*reviewClasses, class)
		mu.Unlock()
		return fake.AdmitReview(ctx, role, runID, id, class, at)
	}
	p.engineOptions = append(p.engineOptions, engine.WithProjectAuthority(func(
		ctx context.Context, tx *store.ReadTx, project domain.ProjectID,
	) (engine.ProjectAuthority, error) {
		authority, err := daemoncompose.StoredProjectAuthority(ctx, tx, project)
		authority.SettingsRevision = 0
		return authority, err
	}))
	p.workflow = p.newEngine(t, productionCrashSeams{}, true)
	return reviewClasses
}

func TestAStoredMoveVerifiesAndReviewsWithNoWard(t *testing.T) {
	t.Parallel()
	p, port, builder := newMovedProjectHarness(t, mixedRecipe, movedProject{})
	reviews := storeImageProjectAuthority(t, p, true)
	p.publishReady(t)
	assertNoWardVerification(t, p, port, builder)
	if port.count() != 2 {
		t.Fatalf("ran %d checks, want one per command", port.count())
	}
	if len(*reviews) == 0 || slices.ContainsFunc(*reviews, func(class domain.RunnerBackendClass) bool {
		return class != domain.BackendCordonedHostProcess
	}) {
		t.Fatalf("review admitted as %v, want every review cordoned", *reviews)
	}
}

func TestAnImageProjectWithNoStoredMoveRunsAsToday(t *testing.T) {
	t.Parallel()
	p, port, builder := newMovedProjectHarness(t, []byte(`{"commands":[["/usr/bin/true"]],"capture":"none"}`), movedProject{})
	reviews := storeImageProjectAuthority(t, p, false)
	p.publishReady(t)
	if port.count() != 0 || p.room.runs != 1 || len(builder.requests) != 1 {
		t.Fatalf("ran %d checks, %d ward commands, %d image builds; want today's ward verification",
			port.count(), p.room.runs, len(builder.requests))
	}
	if len(*reviews) == 0 || slices.Contains(*reviews, domain.BackendCordonedHostProcess) {
		t.Fatalf("review admitted as %v, want no cordoned review", *reviews)
	}
}
