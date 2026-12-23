package daemoncompose

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	execfake "github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

const (
	wiringProject    = domain.ProjectID("project-1")
	wiringDevice     = domain.DeviceID("device-wiring")
	wiringIssue      = 7
	wiringEngineRun  = domain.RunID("run-wiring-engine")
	wiringReentryRun = domain.RunID("run-wiring-reentry")
)

type wiredDaemon struct {
	store     *store.Store
	late      *StartupBindings
	attention *signet.Service
	engine    *engine.Engine
	driver    *execfake.StageDriver
}

func composeWiredDaemon(
	t *testing.T, intake intakeFixture, readiness *projectReadinessSet, manual engine.ManualInitiator,
	projects ...domain.ProjectID,
) (*wiredDaemon, *ClaudeComposition) {
	t.Helper()
	d := &wiredDaemon{store: intake.store, late: &StartupBindings{}}
	var doctorAvailable atomic.Bool
	d.attention = newAttentionService(d.store, intake.blobs, StartOptions{Now: func() time.Time { return intake.now }},
		nil, "wiring-test", domain.ConnectionLoopback, nil,
		func(project domain.ProjectID) (engine.ManualInitiator, bool) {
			return manual, slices.Contains(projects, project)
		},
		nil, 0, &doctorAvailable, d.late, engine.NewRunningWork(), engine.NewVerificationProgress())
	wiring := &ClaudeComposition{
		readiness: readiness,
		janitor:   &janitorSession{janitor: &stubJanitorRunner{}},
		observePull: func(context.Context, string, int) (publish.PullObservation, error) {
			observed := exactPull("open", false)
			observed.HeadSHA = reentryTestNewHead
			return observed, nil
		},
		observeIssue: func(_ context.Context, _ string, number int) (publish.IssueObservation, error) {
			return publish.IssueObservation{Number: number, State: "open"}, nil
		},
		observeLabelIssues: func(context.Context, string, string) (publish.LabelIssuesObservation, error) {
			return publish.LabelIssuesObservation{Issues: labeledOpen(wiringIssue), RepositoryID: tipWatchRepositoryID}, nil
		},
	}
	d.late.claude.Store(wiring)

	var err error
	d.driver = execfake.NewStageDriver()
	if d.engine, err = newClaudeEngine(d.store, d.attention, d.driver, wiring); err != nil {
		t.Fatal(err)
	}
	if err := d.store.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.PutDevice(t.Context(), domain.Device{
			ID: wiringDevice, DisplayName: "Mac", Status: domain.DeviceActive, PairedAt: intake.now,
			Scope: domain.DeviceScopeOperator,
		})
	}); err != nil {
		t.Fatal(err)
	}
	return d, wiring
}

type wiringFixture struct {
	*wiredDaemon
	t         *testing.T
	readiness *readinessFixture
	evaluator *projectReadinessEvaluator
	loops     *ClaudeLoops
	initiator IntakeInitiator
	readyItem domain.AttentionItem
}

func newWiringFixture(t *testing.T) *wiringFixture {
	t.Helper()
	intake := newIntakeFixture(t)
	f := &wiringFixture{
		t:         t,
		readiness: readinessFixtureOn(t, intake.store),
		initiator: intakeInitiatorFor(t, domain.InitiatorModePropose, domain.ProvenanceOverride, 5),
		readyItem: reentryReadyItem(t, intake.store, wiringReentryRun),
	}
	f.initiator.ProjectID, f.initiator.Repo, f.initiator.RepositoryID = wiringProject, testTipWatch.Repo, tipWatchRepositoryID
	f.readiness.authority.ProjectID = wiringProject
	f.evaluator = f.readiness.evaluator(nil)
	if readiness := f.readiness.evaluate(f.evaluator); !readiness.Ready() {
		t.Fatalf("fresh project not ready: %+v", readiness.NotPassed())
	}

	manual := engine.ManualInitiator{PolicyKeys: f.initiator.PolicyKeys, CommitAuthor: f.initiator.CommitAuthor}
	var wiring *ClaudeComposition
	f.wiredDaemon, wiring = composeWiredDaemon(t, intake,
		readinessSetOf(f.evaluator), manual, wiringProject)

	noop := func(context.Context) error { return nil }
	var err error
	f.loops, err = ComposeClaudeLoops(t.Context(), f.store, f.attention, intake.blobs, ClaudeStartupConfig{
		Claude:           &ClaudeDriverConfig{OperatingMode: domain.ModeAttendedDev},
		DoctorInterval:   time.Hour,
		IntakeInitiators: []IntakeInitiator{f.initiator},
	}, wiring, intake.engine, nil, noop, noop, f.late, &sync.Mutex{})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *wiringFixture) queueEngineRun(t *testing.T) {
	t.Helper()
	f.approveRun(t, wiringProject, wiringEngineRun, "cmd-approve")
	f.requestStage(t, wiringEngineRun, "cmd-discuss")
}

func (d *wiredDaemon) approveRun(t *testing.T, project domain.ProjectID, run domain.RunID, approve string) {
	t.Helper()
	queued, err := d.engine.StartFakeRun(t.Context(), engine.FakeRunSpec{
		RunID: run, ProjectID: project,
		SpecDigest:   domain.Digest("sha256:" + strings.Repeat("1", 64)),
		PolicyDigest: domain.Digest("sha256:" + strings.Repeat("2", 64)),
	})
	if err != nil {
		t.Fatal(err)
	}
	d.decide(t, "approval-"+queued.ID, approve, domain.ActionApprove, "")
	if _, err := d.engine.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func (d *wiredDaemon) requestStage(t *testing.T, run domain.RunID, discuss string) {
	t.Helper()
	d.driver.Script(domain.InvocationID("inv-"+discuss), execfake.StageScript{RunningInspects: 100, Outcome: execfake.OutcomeComplete})
	d.decide(t, "feedback-"+run, discuss, domain.ActionDiscuss, "proceed with stage work")
}

func (d *wiredDaemon) decide(t *testing.T, card domain.RunID, commandID string, action domain.Action, message string) {
	t.Helper()
	snap, err := d.attention.GetAttentionItem(t.Context(), domain.ItemID(card))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.attention.Submit(t.Context(), signet.ClientCommand{
		CommandID: commandID, DeviceID: wiringDevice, ExpectedEntityVersion: snap.EntityVersion,
		Payload: signet.DecisionPayload{
			ItemID: snap.Item.ID, ItemVersion: snap.Item.ItemVersion, Action: action, Message: message,
		},
	}); err != nil {
		t.Fatal(err)
	}
}

func (f *wiringFixture) engineStarted(t *testing.T) bool {
	t.Helper()
	return f.started(t, "cmd-discuss")
}

func (d *wiredDaemon) started(t *testing.T, discuss string) bool {
	t.Helper()
	if _, err := d.engine.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, started := d.driver.StartSpec(domain.InvocationID("inv-" + discuss))
	return started
}

func (f *wiringFixture) submit(t *testing.T, commandID string) error {
	t.Helper()
	return f.submitTo(t, wiringProject, commandID)
}

func (d *wiredDaemon) submitTo(t *testing.T, project domain.ProjectID, commandID string) error {
	t.Helper()
	_, err := d.attention.Submit(t.Context(), signet.ClientCommand{
		CommandID: commandID, DeviceID: wiringDevice, Kind: domain.CommandKindSubmitTask,
		SubmitTask: signet.SubmitTaskPayload{ProjectID: project, Source: "New work"},
	})
	return err
}

func (d *wiredDaemon) submitted(t *testing.T, commandID string) bool {
	t.Helper()
	err := d.store.Read(t.Context(), func(tx *store.ReadTx) error {
		_, err := tx.GetTaskSubmission(t.Context(), commandID)
		return err
	})
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}
	return err == nil
}

func (f *wiringFixture) controlGate(t *testing.T) error {
	t.Helper()
	return f.gateFor(t, wiringProject)
}

func (d *wiredDaemon) gateFor(t *testing.T, project domain.ProjectID) error {
	t.Helper()
	return d.store.Read(t.Context(), func(tx *store.ReadTx) error {
		return d.late.ProjectReadinessGate(t.Context(), tx, project)
	})
}

func (f *wiringFixture) intake(t *testing.T) error {
	t.Helper()
	return f.loops.IntakeReconcilerLoop.reconcilePresent(t.Context(), f.initiator, wiringIssue)
}

func (f *wiringFixture) admitted(t *testing.T) bool {
	t.Helper()
	var admitted bool
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		occurrence, _, err := tx.LatestIntakeOccurrence(t.Context(), tipWatchRepositoryID, wiringIssue, f.initiator.Label)
		admitted = occurrence.Admission != nil
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return admitted
}

func TestComposedDaemonAppliesTheReadinessGateWhereWorkStarts(t *testing.T) {
	t.Parallel()
	f := newWiringFixture(t)
	f.queueEngineRun(t)

	f.readiness.trust(readinessReviewDigest, selectorRepositoryID+1, "broken/**")
	f.readiness.refresh(f.evaluator)
	if f.engineStarted(t) {
		t.Error("the engine started a run while the project was not ready")
	}
	if err := f.submit(t, "cmd-broken"); !errors.Is(err, domain.ErrProjectNotReady) || f.submitted(t, "cmd-broken") {
		t.Errorf("client submission while not ready = %v, want ErrProjectNotReady and no record", err)
	}
	if err := f.controlGate(t); !errors.Is(err, domain.ErrProjectNotReady) {
		t.Errorf("control routes' gate while not ready = %v, want ErrProjectNotReady", err)
	}
	if err := f.intake(t); !errors.Is(err, domain.ErrProjectNotReady) || f.admitted(t) {
		t.Errorf("label intake while not ready = %v, want ErrProjectNotReady and no admission", err)
	}
	if failures, err := reconcileActiveResource(f.loops.ActiveReconciler, t.Context()); err != nil ||
		len(failures) != 1 || !errors.Is(failures[0], domain.ErrProjectNotReady) {
		t.Errorf("reconciler re-entry while not ready = %v, %v; want one ErrProjectNotReady failure", failures, err)
	}
	if t.Failed() {
		return
	}
	assertNoReentry(t, f.store, wiringReentryRun)

	f.readiness.trust(readinessReviewDigest, selectorRepositoryID, "repaired/**")
	f.readiness.refresh(f.evaluator)
	if !f.engineStarted(t) {
		t.Error("the engine did not start the held run once the project was ready")
	}
	if err := f.submit(t, "cmd-repaired"); err != nil || !f.submitted(t, "cmd-repaired") {
		t.Errorf("client submission once ready = %v, want accepted and recorded", err)
	}
	if err := f.controlGate(t); err != nil {
		t.Errorf("control routes' gate once ready = %v", err)
	}
	if err := f.intake(t); err != nil || !f.admitted(t) {
		t.Errorf("label intake once ready = %v, want the occurrence admitted", err)
	}
	if failures, err := reconcileActiveResource(f.loops.ActiveReconciler, t.Context()); err != nil || len(failures) != 0 {
		t.Errorf("reconciler re-entry once ready = %v, %v", failures, err)
	}
	assertReentryStarted(t, f.store, f.readyItem,
		domain.ReadinessInvalidationHeadChanged, reentryTestBase, reentryTestNewHead)
}

const (
	wiringUpkeepRecipe = `{"commands":[["npm","test"]],"capture":"none"}`
	wiringManifest     = `{"name":"app","dependencies":{"left":"^1.0.0"}}`
	wiringNewManifest  = `{"name":"app","dependencies":{"left":"^1.0.0","right":"^2.0.0"}}`
)

func wiringLock(manifest string, packages ...string) string {
	lock := `{"lockfileVersion":3,"packages":{"":` + manifest
	for _, pkg := range packages {
		name, version, _ := strings.Cut(pkg, "@")
		lock += fmt.Sprintf(`,"node_modules/%[1]s":{"version":"%[2]s",`+
			`"resolved":"https://registry.npmjs.org/%[1]s/-/%[1]s-%[2]s.tgz","integrity":"sha512-%[3]s=="}`,
			name, version, strings.Repeat("A", 86))
	}
	return lock + "}}"
}

func wiringSHA256(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

type wiringBuilder struct{ commits []string }

func (b *wiringBuilder) Build(_ context.Context, request projectimage.Request) (domain.ProjectImage, error) {
	b.commits = append(b.commits, request.CommitSHA)
	return domain.ProjectImage{}, errors.New("the wiring test builds nothing")
}

type wiringRoom struct{}

func (wiringRoom) Run(context.Context, string, []string) (verify.StepResult, error) {
	return verify.StepResult{}, errors.New("the recipe-read room runs nothing")
}

func (wiringRoom) ReadRecipe(context.Context) ([]byte, error) { return []byte(wiringUpkeepRecipe), nil }

func TestComposedDaemonBuildsTheImageForANewTip(t *testing.T) {
	t.Parallel()
	source := t.TempDir()
	runSweepGit(t, source, "init", "-q", "-b", "main", "--object-format=sha1")
	commit := func(files map[string]string) string {
		t.Helper()
		for path, content := range files {
			full := filepath.Join(source, path)
			if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		runSweepGit(t, source, "add", "-A")
		runSweepGit(t, source, "commit", "-q", "-m", "change")
		return runSweepGit(t, source, "rev-parse", "HEAD")
	}
	lock := wiringLock(wiringManifest, "left@1.0.0")
	oldTip := commit(map[string]string{
		"package.json": wiringManifest, "package-lock.json": lock, verify.DefaultRecipePath: wiringUpkeepRecipe,
	})
	newTip := commit(map[string]string{
		"package.json": wiringNewManifest, "package-lock.json": wiringLock(wiringNewManifest, "left@1.0.0", "right@2.0.0"),
	})

	image, err := domain.NewProjectImage(domain.ProjectImageInput{
		Repository: testTipWatch.Repo, RepositoryID: testTipWatch.RepositoryID, CommitSHA: oldTip,
		RecipeDigest:       verify.RecipeDigest([]byte(wiringUpkeepRecipe)),
		PreparationCommand: []string{projectimage.PreparationPath},
		BaseImageRef:       domain.ImageRef("ghcr.io/owner/base@sha256:" + strings.Repeat("c", 64)),
		ImageRef:           domain.ImageRef("ghcr.io/owner/project@sha256:" + strings.Repeat("d", 64)),
		Environment: &domain.ProjectImageEnvironment{
			PackageJSONSHA256: wiringSHA256(wiringManifest), PackageLockSHA256: wiringSHA256(lock),
			PreparationDigest: projectimage.PreparationDigest(),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	st := schedTestStore(t)
	if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		if err := tx.RecordProjectImage(t.Context(), image); err != nil {
			return err
		}
		if err := tx.AdvanceAdmittedImagePointer(t.Context(), domain.AdmittedImagePointer{
			RepositoryID: image.RepositoryID, Repository: image.Repository, Harness: domain.HarnessClientClaudeCode,
			ImageID: image.ID, ImageRef: image.ImageRef, AdvancedAt: activeResourceTestTime,
		}); err != nil {
			return err
		}
		return tx.RegisterProject(t.Context(), domain.Project{
			ID: wiringProject, Repo: testTipWatch.Repo, RepositoryID: testTipWatch.RepositoryID,
		})
	}); err != nil {
		t.Fatal(err)
	}
	blobs, err := signet.NewBlobStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	seedRoot := t.TempDir()

	synctest.Test(t, func(t *testing.T) {
		attention := signet.NewService(st)
		tip := oldTip
		wiring := &ClaudeComposition{
			janitor: &janitorSession{janitor: &stubJanitorRunner{}},
			observePull: func(context.Context, string, int) (publish.PullObservation, error) {
				return publish.PullObservation{}, errors.New("no pull request is watched")
			},
			observeRepositoryTip: func(context.Context, string, string) (string, error) { return tip, nil },
			fetchTip: func(_ context.Context, _, _, tipSHA, dir string) (int64, error) {
				runSweepGit(t, source, "clone", "-q", "--no-hardlinks", source, dir)
				runSweepGit(t, dir, "checkout", "-q", "--detach", tipSHA)
				return testTipWatch.RepositoryID, nil
			},
		}
		cfg := ClaudeStartupConfig{
			Claude: &ClaudeDriverConfig{
				SeedRoot: seedRoot, Repo: testTipWatch.Repo, RepositoryID: testTipWatch.RepositoryID,
				BaseRef: testTipWatch.Branch, OperatingMode: domain.ModeUnattended,
			},
			DoctorInterval: time.Hour,
			Now:            func() time.Time { return activeResourceTestTime },
		}
		wiring.loops, err = servedLoops(t.Context(), st, cfg, wiring, map[domain.ProjectID]engine.ManualInitiator{
			wiringProject: {PolicyKeys: []domain.PolicyKey{{
				Key: domain.RegistrySetPolicyKey, Value: `["registry.npmjs.org"]`,
			}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		builder := &wiringBuilder{}
		var doctorLock sync.Mutex
		upkeeps, err := composeImageUpkeeps(st, attention, blobs, cfg, wiring, &engine.ProjectImageRebuild{
			Builder: builder, Inputs: projectimage.BuildInputs{BaseBuildRef: "freeside-agent-claude:local"},
		}, wiring.loops, &doctorLock)
		if err != nil {
			t.Fatal(err)
		}
		for _, upkeep := range upkeeps.all() {
			upkeep.NewRoom = func(domain.ProjectImage, runnerio.ContainerSize) (engine.ProductionVerificationRoom, error) {
				return wiringRoom{}, nil
			}
		}
		noop := func(context.Context) error { return nil }
		late := &StartupBindings{}
		late.claude.Store(wiring)
		loops, err := ComposeClaudeLoops(t.Context(), st, attention, blobs, cfg, wiring, nil, upkeeps,
			noop, noop, late, &doctorLock)
		if err != nil {
			t.Fatal(err)
		}

		var logs lockedBuffer
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			loops.UpkeepTrigger.Run(ctx, slog.New(slog.NewTextHandler(&logs, nil)))
		}()
		synctest.Wait()
		if started := logs.String(); started != "" || len(builder.commits) != 0 {
			t.Errorf("start pass built %v, logs:\n%s\nwant the image found current at the old tip", builder.commits, started)
		}
		tip = newTip
		if failures := reconcileTipWatch(t, loops.ActiveReconciler); len(failures) != 0 {
			t.Errorf("reconciler pass at the new tip = %v", failures)
		}
		synctest.Wait()
		cancel()
		<-done
		if !slices.Equal(builder.commits, []string{newTip}) {
			t.Errorf("builder received %v, want one build for the new tip %s; logs:\n%s", builder.commits, newTip, logs.String())
		}
	})
}

type twoProjectWiring struct {
	*wiredDaemon
	set    *projectReadinessSet
	served []*readinessFixture
}

func newTwoProjectWiring(t *testing.T) *twoProjectWiring {
	t.Helper()
	intake := newIntakeFixture(t)
	widgets := readinessFixtureOn(t, intake.store)
	w := &twoProjectWiring{served: []*readinessFixture{widgets, widgets.secondProject()}}
	var projects []ServedProject
	repositoryIDs := map[string]int64{}
	for _, f := range w.served {
		project := noImageServed(f.authority.ProjectID, f.authority.Repo, f.authority.RepositoryID, f.authority.BaseRef)
		project.SettingsRevisions = &domain.SettingsRevisions{Instance: 1, Project: storeReadinessSettings(t, f)}
		projects = append(projects, project)
		repositoryIDs[f.authority.Repo] = f.authority.RepositoryID
	}
	w.set = composeProjectReadiness(intake.store, ClaudeDriverConfig{OperatingMode: domain.ModeUnattended}.serving(projects),
		readinessReviewDigest, projectReadinessGitHub{
			observeTip: func(_ context.Context, repo, branch string) (string, error) {
				if branch != "main" {
					return "", fmt.Errorf("%s has no branch %q", repo, branch)
				}
				return selectorBase, nil
			},
			fetchTip: func(_ context.Context, repo, _, _, _ string) (int64, error) {
				return repositoryIDs[repo], nil
			},
			appBotIdentity: &fakeBotIdentity{},
		}, func() time.Time { return widgets.now })
	for _, e := range w.set.evaluators.list() {
		if readiness := widgets.evaluate(e); !readiness.Ready() {
			t.Fatalf("fresh %s not ready: %+v", e.project, readiness.NotPassed())
		}
	}

	initiator := intakeInitiatorFor(t, domain.InitiatorModePropose, domain.ProvenanceOverride, 5)
	w.wiredDaemon, _ = composeWiredDaemon(t, intake, w.set,
		engine.ManualInitiator{PolicyKeys: initiator.PolicyKeys, CommitAuthor: initiator.CommitAuthor},
		readinessProject, otherReadinessProject)
	return w
}

func storeReadinessSettings(t *testing.T, f *readinessFixture) int {
	t.Helper()
	sections := storedProject(f.authority.Repo, f.authority.RepositoryID, "main")
	sections[domain.ProjectSectionApprovedRecipe] = `"` + string(f.authority.ApprovedRecipe) + `"`
	sections[domain.ProjectSectionRecipeBinding] = strings.ReplaceAll(
		sections[domain.ProjectSectionRecipeBinding], storedTestDigest, string(f.authority.ApprovedRecipe))
	var record domain.ProjectSettingsRecord
	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		for _, section := range domain.AllProjectSettingsSections {
			value, ok := sections[section]
			if !ok {
				continue
			}
			if _, err := tx.AppendProjectSettingsRevision(t.Context(), domain.ProjectSettingsInput{
				ProjectID: f.authority.ProjectID, Section: section, Value: json.RawMessage(value), SetBy: "cli:operator",
			}, f.now); err != nil {
				return err
			}
		}
		var err error
		record, err = tx.ProjectSettingsRecord(t.Context(), f.authority.ProjectID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return record.Revision
}

func (w *twoProjectWiring) refresh(t *testing.T) {
	t.Helper()
	if err := w.set.refresh(t.Context(), w.served[0].doctor()); err != nil {
		t.Fatal(err)
	}
}

func refusedForTrust(err error, project domain.ProjectID) bool {
	var notReady *domain.ProjectNotReadyError
	return errors.As(err, &notReady) && notReady.ProjectID == project &&
		len(notReady.NotPassed) > 0 && notReady.NotPassed[0].Check == domain.ProjectReadinessTrustProfile
}

func TestComposedDaemonHoldsOnlyTheProjectWhoseReadinessBroke(t *testing.T) {
	t.Parallel()
	w := newTwoProjectWiring(t)
	for at, fixture := range w.served {
		broken, healthy := fixture.authority.ProjectID, w.served[1-at].authority.ProjectID
		round := "break-" + string(broken)
		discuss := func(project domain.ProjectID) string { return "cmd-discuss-" + round + "-" + string(project) }
		submit := func(project domain.ProjectID, stage string) string {
			return "cmd-submit-" + round + "-" + stage + "-" + string(project)
		}
		run := func(project domain.ProjectID) domain.RunID {
			return domain.RunID("run-" + round + "-" + string(project))
		}
		for _, project := range []domain.ProjectID{broken, healthy} {
			w.approveRun(t, project, run(project), "cmd-approve-"+round+"-"+string(project))
		}
		for _, project := range []domain.ProjectID{broken, healthy} {
			w.requestStage(t, run(project), discuss(project))
		}

		fixture.trust(readinessReviewDigest, fixture.authority.RepositoryID+1, "broken/**")
		w.refresh(t)
		if w.started(t, discuss(broken)) {
			t.Errorf("%s: the engine started a run of the broken project %s", round, broken)
		}
		if !w.started(t, discuss(healthy)) {
			t.Errorf("%s: the engine held a run of the ready project %s", round, healthy)
		}
		if err := w.submitTo(t, broken, submit(broken, "broken")); !refusedForTrust(err, broken) ||
			w.submitted(t, submit(broken, "broken")) {
			t.Errorf("%s: client submission to the broken project = %v, want its trust_profile refusal and no record",
				round, err)
		}
		if err := w.submitTo(t, healthy, submit(healthy, "broken")); err != nil || !w.submitted(t, submit(healthy, "broken")) {
			t.Errorf("%s: client submission to the ready project %s = %v, want accepted and recorded", round, healthy, err)
		}
		if err := w.gateFor(t, broken); !refusedForTrust(err, broken) {
			t.Errorf("%s: control routes' gate for the broken project = %v, want its trust_profile refusal", round, err)
		}
		if err := w.gateFor(t, healthy); err != nil {
			t.Errorf("%s: control routes' gate for the ready project %s = %v", round, healthy, err)
		}

		fixture.trust(readinessReviewDigest, fixture.authority.RepositoryID, "repaired/**")
		w.refresh(t)
		if !w.started(t, discuss(broken)) {
			t.Errorf("%s: the engine did not start the held run once %s was repaired", round, broken)
		}
		if err := w.submitTo(t, broken, submit(broken, "repaired")); err != nil ||
			!w.submitted(t, submit(broken, "repaired")) {
			t.Errorf("%s: client submission once %s was repaired = %v, want accepted and recorded", round, broken, err)
		}
		if err := w.gateFor(t, broken); err != nil {
			t.Errorf("%s: control routes' gate once %s was repaired = %v", round, broken, err)
		}
		if t.Failed() {
			return
		}
	}
}
