package integration_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/domain/domaintest"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func conformantCeiling(t *testing.T) domain.CapabilitySnapshot {
	t.Helper()
	ceiling, ok := domain.ProvableCapabilities(domain.BackendFreshVMReadOnlyVolumeHandoff)
	if !ok {
		t.Fatal("fresh-vm class has no registered ceiling")
	}
	return ceiling
}

func openUnattendedFixture(t *testing.T) *workflowFixture {
	t.Helper()
	return openUnattendedFixtureWithIdentity(t, testIdentity)
}

func openUnattendedFixtureWithIdentity(
	t *testing.T, identity domain.AuthIdentity,
) *workflowFixture {
	t.Helper()
	return openUnattendedFixtureAtWithIdentity(t, t.TempDir(), true, identity)
}

func openUnattendedFixtureWithPoolLimit(
	t *testing.T, identity domain.AuthIdentity, limit int,
) *workflowFixture {
	t.Helper()
	return openUnattendedFixtureWith(t, t.TempDir(), true, identity, limit, nil, nil)
}

func openUnattendedFixtureAt(t *testing.T, root string, seed bool) *workflowFixture {
	t.Helper()
	return openUnattendedFixtureAtWithIdentity(t, root, seed, testIdentity)
}

func openUnattendedFixtureAtWithIdentity(
	t *testing.T, root string, seed bool, identity domain.AuthIdentity,
) *workflowFixture {
	t.Helper()
	return openUnattendedFixtureWith(t, root, seed, identity, testPoolLimit, nil, nil)
}

func openUnattendedFixtureWith(
	t *testing.T, root string, seed bool, identity domain.AuthIdentity, poolLimit int,
	environment func(*engine.AdmissionEnvironment),
	compose func(*store.Store, *signet.BlobStore) []engine.Option,
) *workflowFixture {
	t.Helper()
	ctx := context.Background()
	floor := []exec.Capability{exec.CapPostExitExport}
	profile := unattendedTrustProfile(t)

	env := admissionEnvironment()
	env.OperatingMode = domain.ModeUnattended
	env.ReviewConfigurationDigest = profile.Review.ConfigDigest
	env.Base.Repo, env.Base.RepositoryID = profile.Repo, profile.RepositoryID
	identityID := identity.ID
	env.AuthIdentityID = &identityID
	if environment != nil {
		environment(&env)
	}
	backend := fake.RunnerBackend{
		BackendName: string(domain.BackendFreshVMReadOnlyVolumeHandoff),
		Caps:        exec.NewCapabilitySet(conformantCeiling(t)...),
	}

	st := storetest.Open(t, filepath.Join(root, "freeside.db"), store.Options{
		AdmissionFloors: map[domain.OperatingMode]domain.CapabilitySnapshot{
			domain.ModeUnattended: domain.NewCapabilitySnapshot(floor...),
		},
		ApprovedCredentialModes: []domain.CredentialMode{domain.CredentialSubscriptionContained},
		BackupHealthSource: store.BackupHealthSourceFunc(func(
			context.Context, store.BackupHealthContext,
		) (domain.BackupHealth, error) {
			return domain.BackupHealth{
				Encryption:         domain.BackupHealthHealthy,
				CheckpointCurrency: domain.BackupHealthHealthy,
				ArtifactClosure:    domain.BackupHealthHealthy,
				RestoreTestAge:     domain.BackupHealthHealthy,
			}, nil
		}),
	})
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		if !seed {
			return nil
		}
		if err := storetest.RecordIdentityOnPool(ctx, tx, identity, poolLimit, admittedAt); err != nil {
			return err
		}
		if err := tx.RecordTrustProfile(ctx, profile, admittedAt); err != nil {
			return err
		}
		conformance, err := domain.NewBackendConformance(domain.BackendConformanceInput{
			Backend:             domain.BackendFreshVMReadOnlyVolumeHandoff,
			Outcome:             domain.ConformancePassed,
			ConfigurationDigest: backend.ConfigurationDigest(),
			Capabilities:        conformantCeiling(t),
			ProvedAt:            admittedAt,
		})
		if err != nil {
			return err
		}
		_, err = tx.RecordBackendConformance(ctx, domain.DaemonHostID, conformance)
		return err
	}); err != nil {
		t.Fatalf("seed identity, profile, and conformance: %v", err)
	}
	blobs, err := signet.NewBlobStore(filepath.Join(root, "blobs"))
	if err != nil {
		t.Fatalf("signet.NewBlobStore: %v", err)
	}
	attention := signet.NewService(st, signet.WithBlobStore(blobs))
	driver, err := fake.NewStageDriverAt(filepath.Join(root, "driver"))
	if err != nil {
		t.Fatalf("fake.NewStageDriverAt: %v", err)
	}
	options := []engine.Option{
		engine.WithAdmission(backend, floor, env, func() time.Time { return admittedAt }),
		wardedProject(env.Base),
	}
	if compose != nil {
		options = append(options, compose(st, blobs)...)
	}
	workflow, err := engine.New(st, attention, driver, options...)
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	return &workflowFixture{
		root: root, store: st, blobs: blobs, signet: attention, driver: driver, engine: workflow,
	}
}

func stopOperations(t *testing.T, f *workflowFixture, commandID string) {
	t.Helper()
	ctx := context.Background()
	posture := domain.HealthPostureBlocking
	carrier, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: domain.ItemID("health-carrier-" + commandID), ProjectID: "proj-235",
		Subject:           domain.Subject{Type: domain.SubjectSystem, ID: "daemon"},
		Type:              domain.AttentionSystemHealth,
		Priority:          domain.PriorityNormal,
		Reason:            "operating-state decision carrier",
		RequestedDecision: []domain.Action{domain.ActionAcknowledge, domain.ActionStopUnattended},
		ItemVersion:       1,
		InterruptionClass: domain.InterruptionExceptional,
		Posture:           &posture,
		Status:            domain.StatusOpen,
	}, nil)
	if err != nil {
		t.Fatalf("NewAttentionItem: %v", err)
	}
	if err := f.signet.PutItem(ctx, carrier); err != nil {
		t.Fatalf("seed carrier: %v", err)
	}
	submitOn(t, f, carrier.ID, commandID, domain.ActionStopUnattended)
}

func resumeOperations(t *testing.T, f *workflowFixture, commandID string) {
	t.Helper()
	ctx := context.Background()
	var noticeID domain.ItemID
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		open, err := tx.ListOpenAttentionItems(ctx, domain.AttentionSystemHealth)
		if err != nil {
			return err
		}
		for _, item := range open {
			if item.Offers(domain.ActionResumeUnattended) {
				noticeID = item.ID
				return nil
			}
		}
		t.Fatal("no open notice offers resume_unattended")
		return nil
	}); err != nil {
		t.Fatalf("find stopped notice: %v", err)
	}
	submitOn(t, f, noticeID, commandID, domain.ActionResumeUnattended)
}

func submitOn(t *testing.T, f *workflowFixture, itemID domain.ItemID, commandID string, action domain.Action) {
	t.Helper()
	ctx := context.Background()
	item, err := f.signet.GetAttentionItem(ctx, itemID)
	if err != nil {
		t.Fatalf("get item %q: %v", itemID, err)
	}
	if _, err := f.signet.Submit(ctx, signet.ClientCommand{
		CommandID: commandID, DeviceID: deviceA, ExpectedEntityVersion: item.EntityVersion,
		Payload: signet.DecisionPayload{
			ItemID: item.Item.ID, Action: action, ItemVersion: item.Item.ItemVersion,
			PRHeadSHA: item.Item.PRHeadSHA, ArtifactDigests: item.Item.ArtifactDigests,
		},
	}); err != nil {
		t.Fatalf("submit %s on %q: %v", action, itemID, err)
	}
}

func TestStopUnattendedHoldsDispatchUntilResume(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := openUnattendedFixture(t)

	_, _, err := dispatchOneInvocation(t, f)
	if err != nil {
		t.Fatalf("first dispatch: %v", err)
	}
	if _, err := f.engine.Reconcile(ctx); err != nil {
		t.Fatalf("accept first turn: %v", err)
	}

	feedback, err := f.signet.GetAttentionItem(ctx, domain.ItemID("feedback-"+string(testRunID)))
	if err != nil {
		t.Fatalf("get feedback item: %v", err)
	}
	secondCommand := "discuss-235-second"
	second := domain.InvocationID("inv-" + secondCommand)
	f.scriptCompletion(second, fake.OutcomeComplete)
	if _, err := f.signet.Submit(ctx, signet.ClientCommand{
		CommandID: secondCommand, DeviceID: deviceA, ExpectedEntityVersion: feedback.EntityVersion,
		Payload: signet.DecisionPayload{
			ItemID: feedback.Item.ID, Action: domain.ActionDiscuss, ItemVersion: feedback.Item.ItemVersion,
			PRHeadSHA: feedback.Item.PRHeadSHA, ArtifactDigests: feedback.Item.ArtifactDigests,
			Message: "Queue one more turn before the operator stops.",
		},
	}); err != nil {
		t.Fatalf("second discuss: %v", err)
	}
	stopOperations(t, f, "stop-1")

	result, err := f.engine.Reconcile(ctx)
	if err != nil {
		t.Fatalf("Reconcile while stopped: %v", err)
	}
	if result.InvocationsStarted != 0 {
		t.Fatalf("Reconcile while stopped started %d invocations, want 0", result.InvocationsStarted)
	}
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		if _, found, err := tx.LookupExecutionAdmission(ctx, second); err != nil {
			return err
		} else if found {
			t.Error("an admission was recorded while stopped")
		}
		pending, err := tx.ListPendingOutbox(ctx, signet.AgentInvocationRequestedKind)
		if err != nil {
			return err
		}
		if len(pending) != 1 {
			t.Errorf("pending intents while stopped = %d, want the held one", len(pending))
		}
		return nil
	}); err != nil {
		t.Fatalf("inspect held state: %v", err)
	}
	if _, ok := f.driver.StartSpec(second); ok {
		t.Fatal("driver started an invocation while stopped")
	}

	var stoppedNotice domain.ItemID
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		open, err := tx.ListOpenAttentionItems(ctx, domain.AttentionSystemHealth)
		if err != nil {
			return err
		}
		for _, item := range open {
			if item.Offers(domain.ActionResumeUnattended) {
				stoppedNotice = item.ID
				return nil
			}
		}
		t.Fatal("no open notice offers resume_unattended while stopped")
		return nil
	}); err != nil {
		t.Fatalf("find stopped notice: %v", err)
	}
	submitOn(t, f, stoppedNotice, "resume-1", domain.ActionResumeUnattended)

	resumed, err := f.engine.Reconcile(ctx)
	if err != nil {
		t.Fatalf("Reconcile after resume: %v", err)
	}
	if resumed.InvocationsStarted != 1 {
		t.Fatalf("Reconcile after resume started %d invocations, want the held one", resumed.InvocationsStarted)
	}
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		_, found, err := tx.LookupExecutionAdmission(ctx, second)
		if err != nil {
			return err
		}
		if !found {
			t.Error("the resumed dispatch recorded no admission")
		}
		return nil
	}); err != nil {
		t.Fatalf("inspect resumed admission: %v", err)
	}
}

func TestStopHoldsAReplayedRecordedAdmission(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := openUnattendedFixture(t)

	f.seed(t)
	f.approve(t)
	feedback := f.openFeedback(t)
	invocation := f.discuss(t, feedback)
	if _, err := f.engine.Reconcile(ctx); err == nil {
		t.Fatal("unscripted start unexpectedly succeeded")
	}
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		_, found, err := tx.LookupExecutionAdmission(ctx, invocation)
		if err != nil {
			return err
		}
		if !found {
			t.Fatal("the failed dispatch recorded no admission")
		}
		return nil
	}); err != nil {
		t.Fatalf("inspect recorded admission: %v", err)
	}

	stopOperations(t, f, "stop-cmd-1")
	f.scriptCompletion(invocation, fake.OutcomeComplete)

	held, err := f.engine.Reconcile(ctx)
	if err != nil {
		t.Fatalf("Reconcile while stopped: %v", err)
	}
	if held.InvocationsStarted != 0 {
		t.Fatalf("replayed dispatch started %d invocations while stopped, want 0", held.InvocationsStarted)
	}
	if _, ok := f.driver.StartSpec(invocation); ok {
		t.Fatal("driver started a recorded admission while stopped")
	}

	resumeOperations(t, f, "resume-cmd-1")
	resumed, err := f.engine.Reconcile(ctx)
	if err != nil {
		t.Fatalf("Reconcile after resume: %v", err)
	}
	if resumed.InvocationsStarted != 1 {
		t.Fatalf("Reconcile after resume started %d invocations, want the held one", resumed.InvocationsStarted)
	}
}

func TestStopDoesNotHoldAcceptanceOfStartedWork(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := openUnattendedFixture(t)

	f.seed(t)
	f.approve(t)
	feedback := f.openFeedback(t)
	invocation := f.discuss(t, feedback)
	if _, err := f.engine.Reconcile(ctx); err == nil {
		t.Fatal("unscripted start unexpectedly succeeded")
	}
	f.scriptCompletion(invocation, fake.OutcomeComplete)
	var stored domain.ExecutionAdmission
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		stored, err = tx.GetExecutionAdmission(ctx, invocation)
		return err
	}); err != nil {
		t.Fatalf("read stored admission: %v", err)
	}
	if err := f.driver.Start(ctx, invocation, exec.StartSpecFromAdmission(stored)); err != nil {
		t.Fatalf("driver start: %v", err)
	}

	stopOperations(t, f, "stop-cmd-2")

	held, err := f.engine.Reconcile(ctx)
	if err != nil {
		t.Fatalf("Reconcile while stopped: %v", err)
	}
	if held.InvocationsStarted != 0 {
		t.Fatalf("Reconcile while stopped started %d invocations, want 0", held.InvocationsStarted)
	}
	if held.ResultsAccepted != 1 {
		t.Fatalf("Reconcile while stopped accepted %d results, want the completed pre-stop work", held.ResultsAccepted)
	}
}

func TestStopHoldsAFreshDispatchUnderAnUnconfiguredEngine(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := openUnattendedFixture(t)

	f.seed(t)
	f.approve(t)
	feedback := f.openFeedback(t)
	invocation := f.discuss(t, feedback)
	f.scriptCompletion(invocation, fake.OutcomeComplete)

	stopOperations(t, f, "stop-cmd-3")

	restarted, err := engine.New(f.store, f.signet, f.driver)
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	held, err := restarted.Reconcile(ctx)
	if err != nil {
		t.Fatalf("Reconcile while stopped: %v", err)
	}
	if held.InvocationsStarted != 0 {
		t.Fatalf("unconfigured fresh dispatch started %d invocations while stopped, want 0", held.InvocationsStarted)
	}
	if _, ok := f.driver.StartSpec(invocation); ok {
		t.Fatal("driver started an unrecorded intent while stopped")
	}

	resumeOperations(t, f, "resume-cmd-2")
	resumed, err := restarted.Reconcile(ctx)
	if err != nil {
		t.Fatalf("Reconcile after resume: %v", err)
	}
	if resumed.InvocationsStarted != 1 {
		t.Fatalf("Reconcile after resume started %d invocations, want the held one", resumed.InvocationsStarted)
	}
}

func TestBlockingItemHoldsAFreshDispatchUnderAnUnconfiguredEngine(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := openUnattendedFixture(t)

	f.seed(t)
	f.approve(t)
	feedback := f.openFeedback(t)
	invocation := f.discuss(t, feedback)
	f.scriptCompletion(invocation, fake.OutcomeComplete)

	posture := domain.HealthPostureBlocking
	blocker, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "health-blocker", ProjectID: "proj-235",
		Subject:           domain.Subject{Type: domain.SubjectSystem, ID: "daemon"},
		Type:              domain.AttentionSystemHealth,
		Priority:          domain.PriorityNormal,
		Reason:            "diagnostic finding",
		RequestedDecision: []domain.Action{domain.ActionAcknowledge},
		ItemVersion:       1,
		InterruptionClass: domain.InterruptionExceptional,
		Posture:           &posture,
		Status:            domain.StatusOpen,
	}, nil)
	if err != nil {
		t.Fatalf("NewAttentionItem: %v", err)
	}
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		return tx.PutAttentionItem(ctx, blocker)
	}); err != nil {
		t.Fatalf("seed blocker: %v", err)
	}

	restarted, err := engine.New(f.store, f.signet, f.driver)
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	held, err := restarted.Reconcile(ctx)
	if err != nil {
		t.Fatalf("Reconcile under a blocking item: %v", err)
	}
	if held.InvocationsStarted != 0 {
		t.Fatalf("unconfigured dispatch started %d invocations under a blocking item, want 0", held.InvocationsStarted)
	}
	if _, ok := f.driver.StartSpec(invocation); ok {
		t.Fatal("driver started an intent under a blocking item")
	}

	resolved := blocker
	resolved.ItemVersion = 2
	resolved.Status = domain.StatusResolved
	if resolved, err = resolved.WithDecidedAt(admittedAt); err != nil {
		t.Fatalf("WithDecidedAt: %v", err)
	}
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		resolved = domaintest.MustConclude(resolved)
		return tx.PutAttentionItem(ctx, resolved)
	}); err != nil {
		t.Fatalf("resolve blocker: %v", err)
	}
	released, err := restarted.Reconcile(ctx)
	if err != nil {
		t.Fatalf("Reconcile after the diagnostic cleared: %v", err)
	}
	if released.InvocationsStarted != 1 {
		t.Fatalf("Reconcile after clearing started %d invocations, want the held one", released.InvocationsStarted)
	}
}

func TestStopHoldsAReplayUnderAnUnconfiguredEngine(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := openUnattendedFixture(t)

	f.seed(t)
	f.approve(t)
	feedback := f.openFeedback(t)
	invocation := f.discuss(t, feedback)
	if _, err := f.engine.Reconcile(ctx); err == nil {
		t.Fatal("unscripted start unexpectedly succeeded")
	}

	stopOperations(t, f, "stop-cmd-4")
	f.scriptCompletion(invocation, fake.OutcomeComplete)

	restarted, err := engine.New(f.store, f.signet, f.driver)
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	held, err := restarted.Reconcile(ctx)
	if err != nil {
		t.Fatalf("Reconcile while stopped: %v", err)
	}
	if held.InvocationsStarted != 0 {
		t.Fatalf("unconfigured replay started %d invocations while stopped, want 0", held.InvocationsStarted)
	}
	if _, ok := f.driver.StartSpec(invocation); ok {
		t.Fatal("driver started a recorded admission while stopped")
	}

	resumeOperations(t, f, "resume-cmd-3")
	resumed, err := restarted.Reconcile(ctx)
	if err != nil {
		t.Fatalf("Reconcile after resume: %v", err)
	}
	if resumed.InvocationsStarted != 1 {
		t.Fatalf("Reconcile after resume started %d invocations, want the held one", resumed.InvocationsStarted)
	}
}
