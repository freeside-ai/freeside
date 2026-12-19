package store_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

var admissionEpoch = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

type admissionFixture struct {
	run       domain.Run
	identity  domain.AuthIdentity
	admission domain.ExecutionAdmission
	poolLimit int
}

func newAdmissionFixture(t *testing.T, mutate func(*domain.ExecutionAdmissionInput)) admissionFixture {
	t.Helper()
	run := domain.Run{
		ID: "run-1", ProjectID: "proj-1", SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy",
		Stages: []domain.Stage{{
			ID: "stage-1", RunID: "run-1", Name: "implementation",
			Attempts: []domain.Attempt{{
				ID: "attempt-1", StageID: "stage-1", Number: 1, InvocationID: "inv-1",
			}},
		}},
	}
	identity := domain.AuthIdentity{
		ID: "auth-1", Provider: "claude", AuthStoreMutationLease: true,
		Interim: domain.InterimClientFacts{AuthStoreVolume: "provider-cred", RefreshStrategy: domain.RefreshOnDemand},
	}
	identityID := identity.ID
	in := domain.ExecutionAdmissionInput{
		InvocationID: "inv-1", RunID: run.ID, StageID: "stage-1", AttemptID: "attempt-1",
		Backend:        "fresh_vm_read_only_volume_handoff",
		Capabilities:   domain.NewCapabilitySnapshot(domain.CapDetachableWorkspace, domain.CapPostExitExport),
		OperatingMode:  domain.ModeAttendedDev,
		CredentialMode: domain.CredentialSubscriptionContained,
		EgressProfile:  domain.EgressProviderOnly,
		ImageRef:       new(domain.ImageRef("ghcr.io/freeside-ai/agent@sha256:" + strings.Repeat("ab", 32))),
		SpecDigest:     run.SpecDigest, PolicyDigest: run.PolicyDigest, InputDigest: "sha256:input",
		Base:           domain.BaseRevision{Repo: "owner/repo", RepositoryID: 424242, BaseRef: "refs/heads/main", BaseSHA: "deadbeef"},
		Workspace:      "ws-1",
		AuthIdentityID: &identityID,
		AdmittedAt:     admissionEpoch,
	}
	if mutate != nil {
		mutate(&in)
	}
	if in.OperatingMode == domain.ModeUnattended &&
		in.BackendConfigurationDigest == "" {
		in.BackendConfigurationDigest = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	}
	admission, err := domain.NewExecutionAdmission(in)
	if err != nil {
		t.Fatalf("NewExecutionAdmission: %v", err)
	}
	return admissionFixture{run: run, identity: identity, admission: admission}
}

func conformantCapabilities(t *testing.T) domain.CapabilitySnapshot {
	t.Helper()
	ceiling, ok := domain.ProvableCapabilities(domain.BackendFreshVMReadOnlyVolumeHandoff)
	if !ok {
		t.Fatal("fresh-vm class has no registered ceiling")
	}
	return ceiling
}

func seedBackendConformance(t *testing.T, s *store.Store) {
	t.Helper()
	record, err := domain.NewBackendConformance(domain.BackendConformanceInput{
		Backend:             domain.BackendFreshVMReadOnlyVolumeHandoff,
		Outcome:             domain.ConformancePassed,
		ConfigurationDigest: "sha256:1111111111111111111111111111111111111111111111111111111111111111",
		Capabilities:        conformantCapabilities(t),
		ProvedAt:            admissionEpoch,
	})
	if err != nil {
		t.Fatalf("NewBackendConformance: %v", err)
	}
	if err := s.WriteInternal(context.Background(), func(tx *store.InternalTx) error {
		_, err := tx.RecordBackendConformance(context.Background(), domain.DaemonHostID, record)
		return err
	}); err != nil {
		t.Fatalf("seed backend conformance: %v", err)
	}
}

func attendedFloors() map[domain.OperatingMode]domain.CapabilitySnapshot {
	return map[domain.OperatingMode]domain.CapabilitySnapshot{
		domain.ModeAttendedDev: domain.NewCapabilitySnapshot(domain.CapPostExitExport),
	}
}

func healthyBackupHealth() domain.BackupHealth {
	return domain.BackupHealth{
		Encryption:         domain.BackupHealthHealthy,
		CheckpointCurrency: domain.BackupHealthHealthy,
		ArtifactClosure:    domain.BackupHealthHealthy,
		RestoreTestAge:     domain.BackupHealthHealthy,
	}
}

func healthyBackupHealthSource() store.BackupHealthSource {
	return store.BackupHealthSourceFunc(func(
		context.Context, store.BackupHealthContext,
	) (domain.BackupHealth, error) {
		return healthyBackupHealth(), nil
	})
}

func openWithFixture(t *testing.T, f admissionFixture, opts store.Options) *store.Store {
	t.Helper()
	return openWithFixtureAt(t, tempDBPath(t), f, opts)
}

func openWithFixtureAt(t *testing.T, path string, f admissionFixture, opts store.Options) *store.Store {
	t.Helper()
	ctx := context.Background()
	s := storetest.Open(t, path, opts)
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutRun(ctx, f.run); err != nil {
			return err
		}
		if f.poolLimit > 0 {
			if err := tx.RecordUsagePool(ctx, domain.UsagePool{
				ID: f.identity.EffectiveUsagePool(), Provider: f.identity.Provider,
				MaxParallelExecutions: f.poolLimit, MaxCallsPerSite: 1,
			}, admissionEpoch); err != nil {
				return err
			}
		}
		return tx.RecordAuthIdentity(ctx, f.identity, admissionEpoch)
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	seedBackendConformance(t, s)
	return s
}

func recordAdmission(t *testing.T, s *store.Store, admission domain.ExecutionAdmission) error {
	t.Helper()
	return s.Write(context.Background(), func(tx *store.WriteTx) error {
		return tx.RecordExecutionAdmission(context.Background(), admission)
	})
}

func TestExecutionAdmissionRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newAdmissionFixture(t, nil)
	s := openWithFixture(t, f, store.Options{AdmissionFloors: attendedFloors()})

	if err := recordAdmission(t, s, f.admission); err != nil {
		t.Fatalf("record: %v", err)
	}
	if err := recordAdmission(t, s, f.admission); err != nil {
		t.Fatalf("identical replay must converge: %v", err)
	}

	var got domain.ExecutionAdmission
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		got, err = tx.GetExecutionAdmission(ctx, "inv-1")
		return err
	}); err != nil {
		t.Fatalf("GetExecutionAdmission: %v", err)
	}
	if got.ID != f.admission.ID || !got.AdmittedAt.Equal(f.admission.AdmittedAt) ||
		!got.Capabilities.Has(domain.CapDetachableWorkspace) {
		t.Fatalf("round-tripped admission = %+v, want %+v", got, f.admission)
	}

	diverged := newAdmissionFixture(t, func(in *domain.ExecutionAdmissionInput) {
		in.InputDigest = "sha256:other-input"
	})
	if err := recordAdmission(t, s, diverged.admission); !errors.Is(err, store.ErrImmutableConflict) {
		t.Fatalf("divergent replay = %v, want %v", err, store.ErrImmutableConflict)
	}

	var listed []domain.ExecutionAdmission
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		listed, err = tx.ListRunExecutionAdmissions(ctx, "run-1")
		return err
	}); err != nil {
		t.Fatalf("ListRunExecutionAdmissions: %v", err)
	}
	if len(listed) != 1 || listed[0].ID != f.admission.ID {
		t.Fatalf("listed = %+v, want the one recorded admission", listed)
	}
}

func TestActiveUsagePoolSlotCountRejectsUnknownPool(t *testing.T) {
	t.Parallel()
	f := newAdmissionFixture(t, nil)
	s := openWithFixture(t, f, store.Options{AdmissionFloors: attendedFloors()})
	err := s.Read(context.Background(), func(tx *store.ReadTx) error {
		_, err := tx.ActiveUsagePoolSlotCount(context.Background(), "pool-unknown")
		return err
	})
	if !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown pool count = %v, want %v", err, store.ErrNotFound)
	}
}

func TestExecutionAdmissionRegatedAgainstCurrentFloor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newAdmissionFixture(t, nil)
	path := tempDBPath(t)

	s := storetest.Open(t, path, store.Options{AdmissionFloors: attendedFloors()})
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutRun(ctx, f.run); err != nil {
			return err
		}
		if err := tx.RecordAuthIdentity(ctx, f.identity, admissionEpoch); err != nil {
			return err
		}
		return tx.RecordExecutionAdmission(ctx, f.admission)
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	raised := storetest.Open(t, path, store.Options{
		AdmissionFloors: map[domain.OperatingMode]domain.CapabilitySnapshot{
			domain.ModeAttendedDev: domain.NewCapabilitySnapshot(domain.CapNetworklessExport),
		},
	})

	err := raised.Read(ctx, func(tx *store.ReadTx) error {
		_, err := tx.GetExecutionAdmission(ctx, "inv-1")
		return err
	})
	if !errors.Is(err, domain.ErrCapabilityBelowFloor) {
		t.Fatalf("get under a raised floor = %v, want %v", err, domain.ErrCapabilityBelowFloor)
	}
	err = raised.Read(ctx, func(tx *store.ReadTx) error {
		_, err := tx.ListRunExecutionAdmissions(ctx, "run-1")
		return err
	})
	if !errors.Is(err, domain.ErrCapabilityBelowFloor) {
		t.Fatalf("list under a raised floor = %v, want %v", err, domain.ErrCapabilityBelowFloor)
	}
}

func TestExecutionAdmissionUnconfiguredFloorFailsClosed(t *testing.T) {
	t.Parallel()
	f := newAdmissionFixture(t, nil)
	s := openWithFixture(t, f, store.Options{})
	if err := recordAdmission(t, s, f.admission); !errors.Is(err, domain.ErrUnknownAdmissionFloor) {
		t.Fatalf("record with no floors = %v, want %v", err, domain.ErrUnknownAdmissionFloor)
	}
}

func TestExecutionAdmissionRejectsRetiredWaiver(t *testing.T) {
	t.Parallel()
	activeProfile := testTrustProfile(t, "owner/repo", 424242).ProfileDigest
	f := newAdmissionFixture(t, func(in *domain.ExecutionAdmissionInput) {
		in.OperatingMode = domain.ModeUnattended
		in.Capabilities = conformantCapabilities(t)
		in.TrustProfileDigest = &activeProfile
		in.BackupEncryptionWaiver = &domain.BackupEncryptionWaiver{
			RepositoryID: 424242, Reason: "phase 1a.2 supervised runs",
		}
	})
	s := openWithFixture(t, f, store.Options{})
	if err := recordAdmission(t, s, f.admission); !errors.Is(err, domain.ErrBackupEncryptionWaiverUnsupported) {
		t.Fatalf("record waiver-bearing admission = %v, want %v",
			err, domain.ErrBackupEncryptionWaiverUnsupported)
	}
}

func TestRecordExecutionAdmissionReservingRefusesWaiverOnLaterOffer(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	profile := testTrustProfile(t, "owner/repo", 424242)
	const configDigest = domain.Digest("sha256:1111111111111111111111111111111111111111111111111111111111111111")
	offer := func(host domain.ExecutionHostID, waiver *domain.BackupEncryptionWaiver) domain.ExecutionAdmission {
		t.Helper()
		return newAdmissionFixture(t, func(in *domain.ExecutionAdmissionInput) {
			in.Backend = string(domain.BackendCordonedHostProcess)
			in.Capabilities = domain.CordonedCapabilities()
			in.BackendConfigurationDigest = configDigest
			in.OperatingMode = domain.ModeUnattended
			in.EgressProfile = domain.EgressHostOpen
			in.TrustProfileDigest = &profile.ProfileDigest
			in.BackupEncryptionWaiver = waiver
			in.ExecutionHostID = host
		}).admission
	}
	base := newAdmissionFixture(t, nil)
	s := storetest.Open(t, tempDBPath(t), unattendedSupersedeOptions())
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.RegisterProject(ctx, domain.Project{
			ID: "proj-1", Repo: "owner/repo", RepositoryID: 424242,
		}); err != nil {
			return err
		}
		task, err := tx.GetOrCreateTask(ctx, "proj-1", domain.SpecificationSource{
			Kind: domain.SpecificationSourceIssueSubject,
			IssueSubject: &domain.IssueSubjectRef{
				Repo: "owner/repo", RepositoryID: 424242, IssueNumber: 1,
			},
		})
		if err != nil {
			return err
		}
		base.run.TaskID = task.ID
		if err := tx.PutRun(ctx, base.run); err != nil {
			return err
		}
		if err := tx.RecordAuthIdentity(ctx, base.identity, admissionEpoch); err != nil {
			return err
		}
		if err := tx.AddExecutionHost(ctx, extraExecutionHost("a-studio", "studio")); err != nil {
			return err
		}
		_, err = tx.SetExecutionHostCondition(
			ctx, domain.DaemonHostID, domain.ExecutionHostMemoryPressure, admissionEpoch,
		)
		return err
	}); err != nil {
		t.Fatalf("seed store: %v", err)
	}
	recordTrustProfileRevision(t, s, profile, admissionEpoch)
	cordonedProof, err := domain.NewBackendConformance(domain.BackendConformanceInput{
		Backend:             domain.BackendCordonedHostProcess,
		Outcome:             domain.ConformancePassed,
		ConfigurationDigest: configDigest,
		Capabilities:        domain.CordonedCapabilities(),
		ProvedAt:            admissionEpoch,
	})
	if err != nil {
		t.Fatalf("NewBackendConformance: %v", err)
	}
	recordConformanceOn(t, s, domain.DaemonHostID, cordonedProof)
	recordConformanceOn(t, s, "a-studio", cordonedProof)

	requireNoStoredAdmission := func() {
		t.Helper()
		var (
			got   domain.ExecutionAdmission
			found bool
		)
		if err := s.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			got, found, err = tx.LookupExecutionAdmission(ctx, base.admission.InvocationID)
			return err
		}); err != nil {
			t.Fatalf("LookupExecutionAdmission: %v", err)
		}
		if found {
			t.Fatalf("stored admission %s on host %q (waiver=%+v), want no row",
				got.ID, got.Host(), got.BackupEncryptionWaiver)
		}
	}

	waiverA := &domain.BackupEncryptionWaiver{RepositoryID: 424242, Reason: "phase 1a.2 supervised runs"}
	waiverB := &domain.BackupEncryptionWaiver{RepositoryID: 424242, Reason: "phase 1a.2 supervised runs"}

	mixed := store.AdmissionOffers{
		Admissions: []domain.ExecutionAdmission{
			offer(domain.DaemonHostID, nil),
			offer("a-studio", waiverA),
		},
	}
	var chosen domain.ExecutionAdmission
	err = s.Write(ctx, func(tx *store.WriteTx) error {
		var err error
		chosen, err = tx.RecordExecutionAdmissionReserving(ctx, mixed, nil)
		return err
	})
	if !errors.Is(err, store.ErrInvalidAdmissionOffers) {
		t.Fatalf("record mixed-waiver offers = (%s on %q, %v), want %v",
			chosen.ID, chosen.Host(), err, store.ErrInvalidAdmissionOffers)
	}
	requireNoStoredAdmission()

	uniform := store.AdmissionOffers{
		Admissions: []domain.ExecutionAdmission{
			offer(domain.DaemonHostID, waiverA),
			offer("a-studio", waiverB),
		},
	}
	err = s.Write(ctx, func(tx *store.WriteTx) error {
		_, err := tx.RecordExecutionAdmissionReserving(ctx, uniform, nil)
		return err
	})
	if !errors.Is(err, domain.ErrBackupEncryptionWaiverUnsupported) {
		t.Fatalf("record uniform-waiver offers = %v, want %v",
			err, domain.ErrBackupEncryptionWaiverUnsupported)
	}
	requireNoStoredAdmission()
}

func testTrustProfile(t *testing.T, repo string, repositoryID int64) domain.AutomationTrustProfile {
	t.Helper()
	profile, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo: repo, RepositoryID: repositoryID,
		PRExecution:                domain.PRExecutionAuditedSameRepo,
		CandidateAutomationChanges: domain.AutomationChangesBlocked,
		PRGitHubTokenPermissions:   domain.TokenPermissionsReadOnly,
		CommitPlan:                 domain.CommitPlanSingleCommit,
		MessageRuleset:             domain.MessageRulesetGitHub1,
		WorkflowAuditDigest:        "sha256:workflow-audit",
		Review: domain.ReviewSettings{
			Mode: domain.ReviewFreesideInvoked, ConfigDigest: "sha256:review-config",
		},
	})
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile: %v", err)
	}
	return profile
}

func seedTrustProfile(t *testing.T, s *store.Store, repo string, repositoryID int64) {
	t.Helper()
	ctx := context.Background()
	profile, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo: repo, RepositoryID: repositoryID,
		PRExecution:                domain.PRExecutionAuditedSameRepo,
		CandidateAutomationChanges: domain.AutomationChangesBlocked,
		PRGitHubTokenPermissions:   domain.TokenPermissionsReadOnly,
		CommitPlan:                 domain.CommitPlanSingleCommit,
		MessageRuleset:             domain.MessageRulesetGitHub1,
		WorkflowAuditDigest:        "sha256:workflow-audit",
		Review: domain.ReviewSettings{
			Mode: domain.ReviewFreesideInvoked, ConfigDigest: "sha256:review-config",
		},
	})
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile: %v", err)
	}
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordTrustProfile(ctx, profile, admissionEpoch)
	}); err != nil {
		t.Fatalf("RecordTrustProfile: %v", err)
	}
}

func reviewConfigurationRevision(
	t *testing.T, profile domain.AutomationTrustProfile, configDigest domain.Digest,
) domain.AutomationTrustProfile {
	t.Helper()
	revised, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo:                       profile.Repo,
		RepositoryID:               profile.RepositoryID,
		PRExecution:                profile.PRExecution,
		CandidateAutomationChanges: profile.CandidateAutomationChanges,
		PRGitHubTokenPermissions:   profile.PRGitHubTokenPermissions,
		AllowOIDC:                  profile.AllowOIDC,
		AllowEnvironmentSecrets:    profile.AllowEnvironmentSecrets,
		AllowSecretBearingPRJobs:   profile.AllowSecretBearingPRJobs,
		AllowSelfHostedCI:          profile.AllowSelfHostedCI,
		AllowPullRequestTarget:     profile.AllowPullRequestTarget,
		AllowReusableWorkflows:     profile.AllowReusableWorkflows,
		AllowPackagePublishing:     profile.AllowPackagePublishing,
		AllowArtifactConsumers:     profile.AllowArtifactConsumers,
		CommitPlan:                 profile.CommitPlan,
		MessageRuleset:             profile.MessageRuleset,
		WorkflowAuditDigest:        profile.WorkflowAuditDigest,
		Review: domain.ReviewSettings{
			Mode: profile.Review.Mode, ConfigDigest: configDigest,
		},
		ProtectedPaths: profile.ProtectedPaths,
	})
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile revision: %v", err)
	}
	return revised
}

func recordTrustProfileRevision(
	t *testing.T, s *store.Store, profile domain.AutomationTrustProfile, activatedAt time.Time,
) {
	t.Helper()
	if err := s.WriteInternal(context.Background(), func(tx *store.InternalTx) error {
		return tx.RecordTrustProfile(context.Background(), profile, activatedAt)
	}); err != nil {
		t.Fatalf("RecordTrustProfile revision: %v", err)
	}
}

func recordAdmissionExport(
	t *testing.T, s *store.Store, admission domain.ExecutionAdmission,
) domain.ExecutionExport {
	t.Helper()
	export, err := domain.NewExecutionExport(domain.ExecutionExportInput{
		InvocationID: admission.InvocationID, AdmissionID: admission.ID,
		ObservedBaseSHA: admission.Base.BaseSHA, HeadSHA: "cafebabe",
		ManifestDigest: "sha256:manifest", RecordedAt: admissionEpoch.Add(time.Minute),
	})
	if err != nil {
		t.Fatalf("NewExecutionExport: %v", err)
	}
	if err := s.Write(context.Background(), func(tx *store.WriteTx) error {
		return tx.RecordExecutionExport(context.Background(), export)
	}); err != nil {
		t.Fatalf("RecordExecutionExport: %v", err)
	}
	return export
}

func openTrustBoundAdmission(
	t *testing.T, active domain.AutomationTrustProfile,
) (*store.Store, admissionFixture, domain.ExecutionExport) {
	t.Helper()
	f := newAdmissionFixture(t, func(in *domain.ExecutionAdmissionInput) {
		in.OperatingMode = domain.ModeUnattended
		in.Capabilities = conformantCapabilities(t)
		in.TrustProfileDigest = &active.ProfileDigest
	})
	floors := map[domain.OperatingMode]domain.CapabilitySnapshot{
		domain.ModeUnattended: domain.NewCapabilitySnapshot(domain.CapPostExitExport),
	}
	s := openWithFixture(t, f, store.Options{
		AdmissionFloors:         floors,
		ApprovedCredentialModes: []domain.CredentialMode{domain.CredentialSubscriptionContained},
		BackupHealthSource:      healthyBackupHealthSource(),
	})
	recordTrustProfileRevision(t, s, active, admissionEpoch)
	if err := recordAdmission(t, s, f.admission); err != nil {
		t.Fatalf("record admission: %v", err)
	}
	return s, f, recordAdmissionExport(t, s, f.admission)
}

func recordReviewConfigurationAdoption(
	t *testing.T,
	s *store.Store,
	run domain.Run,
	superseded domain.AutomationTrustProfile,
	superseding domain.AutomationTrustProfile,
) {
	t.Helper()
	ctx := context.Background()
	failure := domain.ReviewFailure{
		RunID: run.ID, InvocationID: "review-config-recovery", Round: 1,
		BaseSHA: "deadbeef", HeadSHA: "cafebabe", Class: domain.ReviewFailureConfiguration,
		Reason:     "trust profile no longer approves the reviewer configuration",
		ObservedAt: admissionEpoch.Add(3 * time.Hour),
	}
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		return tx.PutReviewFailure(ctx, failure)
	}); err != nil {
		t.Fatalf("PutReviewFailure: %v", err)
	}
	var failureDigest domain.Digest
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		failureDigest, err = tx.ReviewFailureBodyDigest(ctx, failure.InvocationID)
		return err
	}); err != nil {
		t.Fatalf("ReviewFailureBodyDigest: %v", err)
	}
	binding := domain.ReviewConfigurationRecoveryBinding{
		RunID: failure.RunID, InvocationID: failure.InvocationID, Round: failure.Round,
		BaseSHA: failure.BaseSHA, HeadSHA: failure.HeadSHA, FailureDigest: failureDigest,
		Repo: superseded.Repo, RepositoryID: superseded.RepositoryID,
		SupersededProfileDigest: superseded.ProfileDigest,
	}
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "review-config-recovery-item", ProjectID: run.ProjectID,
		Subject: domain.Subject{
			Type: domain.SubjectRun, ID: domain.SubjectID(run.ID), RunID: &run.ID,
		},
		Type: domain.AttentionReviewConfiguration, Priority: domain.PriorityHigh,
		Reason:            "review parked on an unapproved configuration",
		RequestedDecision: []domain.Action{domain.ActionAdoptReviewConfiguration},
		PRHeadSHA:         failure.HeadSHA, ReviewConfigurationRecovery: &binding,
		ItemVersion: 1, InterruptionClass: domain.InterruptionPlannedGate,
		Status: domain.StatusOpen,
	}, nil)
	if err != nil {
		t.Fatalf("NewAttentionItem: %v", err)
	}
	commandID := "command-adopt-review-configuration"
	command, err := domain.NewCommand(domain.CommandInput{
		CommandID: commandID, DeviceID: "device-1", ItemID: item.ID,
		ItemVersion: item.ItemVersion, PRHeadSHA: item.PRHeadSHA,
		ArtifactDigests: item.ArtifactDigests, Action: domain.ActionAdoptReviewConfiguration,
	})
	if err != nil {
		t.Fatalf("NewCommand: %v", err)
	}
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutAttentionItem(ctx, item); err != nil {
			return err
		}
		return tx.PutCommand(ctx, command)
	}); err != nil {
		t.Fatalf("record adoption authority: %v", err)
	}
	transition := domain.ReviewConfigurationRecoveryTransition{
		RunID: binding.RunID, InvocationID: binding.InvocationID, Round: binding.Round,
		BaseSHA: binding.BaseSHA, HeadSHA: binding.HeadSHA, FailureDigest: binding.FailureDigest,
		Repo: binding.Repo, RepositoryID: binding.RepositoryID,
		SupersededProfileDigest:  superseded.ProfileDigest,
		SupersedingProfileDigest: superseding.ProfileDigest,
		CommandID:                &commandID,
		Reason:                   "operator adopted the superseding review configuration",
		OccurredAt:               admissionEpoch.Add(4 * time.Hour),
	}
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordReviewConfigurationRecoveryTransition(ctx, transition)
	}); err != nil {
		t.Fatalf("RecordReviewConfigurationRecoveryTransition: %v", err)
	}
}

func TestOptionsAdmissionPolicyIsSnapshotted(t *testing.T) {
	t.Parallel()
	f := newAdmissionFixture(t, nil)
	floors := attendedFloors()
	waiver := int64(42)
	opts := store.Options{AdmissionFloors: floors, BackupEncryptionWaiverRepositoryID: &waiver}
	s := openWithFixture(t, f, opts)

	delete(floors, domain.ModeAttendedDev)
	floors[domain.ModeUnattended] = nil
	waiver = 99

	if err := recordAdmission(t, s, f.admission); err != nil {
		t.Fatalf("policy followed the caller's map after Open: %v", err)
	}
}

func TestExecutionAdmissionMatchesTheRunsDigests(t *testing.T) {
	t.Parallel()
	f := newAdmissionFixture(t, nil)
	s := openWithFixture(t, f, store.Options{AdmissionFloors: attendedFloors()})

	for _, tc := range []struct {
		name   string
		mutate func(*domain.ExecutionAdmissionInput)
	}{
		{"other spec digest", func(in *domain.ExecutionAdmissionInput) { in.SpecDigest = "sha256:other-spec" }},
		{"other policy digest", func(in *domain.ExecutionAdmissionInput) { in.PolicyDigest = "sha256:other-policy" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			substituted := newAdmissionFixture(t, tc.mutate)
			if err := recordAdmission(t, s, substituted.admission); !errors.Is(err, domain.ErrParentKeyMismatch) {
				t.Fatalf("record = %v, want %v", err, domain.ErrParentKeyMismatch)
			}
		})
	}
}

func TestUnattendedAdmissionRequiresATrustedRepository(t *testing.T) {
	t.Parallel()
	activeProfile := testTrustProfile(t, "owner/repo", 424242).ProfileDigest
	unattended := func(in *domain.ExecutionAdmissionInput) {
		in.OperatingMode = domain.ModeUnattended
		in.Capabilities = conformantCapabilities(t)
		in.TrustProfileDigest = &activeProfile
	}
	f := newAdmissionFixture(t, unattended)
	floors := map[domain.OperatingMode]domain.CapabilitySnapshot{
		domain.ModeUnattended: domain.NewCapabilitySnapshot(domain.CapPostExitExport),
	}
	approved := []domain.CredentialMode{domain.CredentialSubscriptionContained}

	untrusted := openWithFixture(t, f, store.Options{
		AdmissionFloors: floors, ApprovedCredentialModes: approved,
		BackupHealthSource: healthyBackupHealthSource(),
	})
	if err := recordAdmission(t, untrusted, f.admission); !errors.Is(err, store.ErrRepositoryUntrusted) {
		t.Fatalf("unattended admission with no profile = %v, want %v", err, store.ErrRepositoryUntrusted)
	}

	drifted := openWithFixture(t, f, store.Options{
		AdmissionFloors: floors, ApprovedCredentialModes: approved,
		BackupHealthSource: healthyBackupHealthSource(),
	})
	seedTrustProfile(t, drifted, f.admission.Base.Repo, 999)
	if err := recordAdmission(t, drifted, f.admission); !errors.Is(err, domain.ErrRepositoryIdentityMismatch) {
		t.Fatalf("unattended admission against a drifted profile = %v, want %v",
			err, domain.ErrRepositoryIdentityMismatch)
	}

	trusted := openWithFixture(t, f, store.Options{
		AdmissionFloors: floors, ApprovedCredentialModes: approved,
		BackupHealthSource: healthyBackupHealthSource(),
	})
	seedTrustProfile(t, trusted, f.admission.Base.Repo, f.admission.Base.RepositoryID)
	if err := recordAdmission(t, trusted, f.admission); err != nil {
		t.Fatalf("unattended admission against its trusted profile: %v", err)
	}

	unapproved := openWithFixture(t, f, store.Options{
		AdmissionFloors: floors,
	})
	seedTrustProfile(t, unapproved, f.admission.Base.Repo, f.admission.Base.RepositoryID)
	if err := recordAdmission(t, unapproved, f.admission); !errors.Is(err, domain.ErrCredentialModeNotApproved) {
		t.Fatalf("unattended admission under an unapproved mode = %v, want %v",
			err, domain.ErrCredentialModeNotApproved)
	}

	attended := newAdmissionFixture(t, nil)
	dev := openWithFixture(t, attended, store.Options{AdmissionFloors: attendedFloors()})
	if err := recordAdmission(t, dev, attended.admission); err != nil {
		t.Fatalf("attended_dev must not require a trust profile: %v", err)
	}
}

func TestUnattendedAdmissionUsesEncryptedBackupHealth(t *testing.T) {
	t.Parallel()
	active := testTrustProfile(t, "owner/repo", 424242).ProfileDigest
	f := newAdmissionFixture(t, func(in *domain.ExecutionAdmissionInput) {
		in.OperatingMode = domain.ModeUnattended
		in.Capabilities = conformantCapabilities(t)
		in.TrustProfileDigest = &active
	})
	s := openWithFixture(t, f, store.Options{
		AdmissionFloors: map[domain.OperatingMode]domain.CapabilitySnapshot{
			domain.ModeUnattended: domain.NewCapabilitySnapshot(domain.CapPostExitExport),
		},
		ApprovedCredentialModes: []domain.CredentialMode{domain.CredentialSubscriptionContained},
		BackupHealthSource:      healthyBackupHealthSource(),
	})
	seedTrustProfile(t, s, f.admission.Base.Repo, f.admission.Base.RepositoryID)

	if err := recordAdmission(t, s, f.admission); err != nil {
		t.Fatalf("unattended admission under encrypted backup health: %v", err)
	}

	attended := newAdmissionFixture(t, nil)
	dev := openWithFixture(t, attended, store.Options{AdmissionFloors: attendedFloors()})
	if err := recordAdmission(t, dev, attended.admission); err != nil {
		t.Fatalf("attended_dev must not require backup authorization: %v", err)
	}
}

func TestBackupHealthIsQueryable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	want := healthyBackupHealth()
	configured := openStore(t, store.Options{BackupHealthSource: healthyBackupHealthSource()})
	got, err := configured.BackupHealth(ctx)
	if err != nil {
		t.Fatalf("BackupHealth: %v", err)
	}
	if got != want {
		t.Fatalf("BackupHealth = %+v, want %+v", got, want)
	}

	unconfigured := openStore(t, store.Options{})
	if _, err := unconfigured.BackupHealth(ctx); !errors.Is(err, domain.ErrBackupHealthUnavailable) {
		t.Fatalf("unconfigured BackupHealth = %v, want %v", err, domain.ErrBackupHealthUnavailable)
	}
}

func TestUnattendedAdmissionRegatesEveryBackupHealthDimension(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	active := testTrustProfile(t, "owner/repo", 424242).ProfileDigest
	f := newAdmissionFixture(t, func(in *domain.ExecutionAdmissionInput) {
		in.OperatingMode = domain.ModeUnattended
		in.Capabilities = conformantCapabilities(t)
		in.TrustProfileDigest = &active
	})

	health := healthyBackupHealth()
	source := store.BackupHealthSourceFunc(func(
		context.Context, store.BackupHealthContext,
	) (domain.BackupHealth, error) {
		return health, nil
	})
	opts := store.Options{
		AdmissionFloors: map[domain.OperatingMode]domain.CapabilitySnapshot{
			domain.ModeUnattended: domain.NewCapabilitySnapshot(domain.CapPostExitExport),
		},
		ApprovedCredentialModes: []domain.CredentialMode{domain.CredentialSubscriptionContained},
		BackupHealthSource:      source,
	}
	s := openWithFixture(t, f, opts)
	seedTrustProfile(t, s, f.admission.Base.Repo, f.admission.Base.RepositoryID)

	cases := []struct {
		name    string
		fail    func(*domain.BackupHealth)
		wantErr error
	}{
		{
			"encryption",
			func(health *domain.BackupHealth) {
				health.Encryption = domain.BackupHealthUnhealthy
			},
			domain.ErrCheckpointNotEncrypted,
		},
		{
			"checkpoint currency",
			func(health *domain.BackupHealth) {
				health.CheckpointCurrency = domain.BackupHealthUnhealthy
			},
			domain.ErrCheckpointNotCurrent,
		},
		{
			"artifact closure",
			func(health *domain.BackupHealth) {
				health.ArtifactClosure = domain.BackupHealthUnhealthy
			},
			domain.ErrArtifactClosureIncomplete,
		},
		{
			"restore-test age",
			func(health *domain.BackupHealth) {
				health.RestoreTestAge = domain.BackupHealthUnhealthy
			},
			domain.ErrRestoreTestStale,
		},
		{
			"missing dimension",
			func(health *domain.BackupHealth) {
				health.RestoreTestAge = ""
			},
			domain.ErrInvalidBackupHealthStatus,
		},
	}
	for _, tc := range cases {
		t.Run("write/"+tc.name, func(t *testing.T) {
			health = healthyBackupHealth()
			tc.fail(&health)
			if err := recordAdmission(t, s, f.admission); !errors.Is(err, tc.wantErr) {
				t.Fatalf("record = %v, want %v", err, tc.wantErr)
			}
		})
	}

	health = healthyBackupHealth()
	if err := recordAdmission(t, s, f.admission); err != nil {
		t.Fatalf("record under healthy backup signal: %v", err)
	}
	for _, tc := range cases {
		t.Run("reconstruction/"+tc.name, func(t *testing.T) {
			health = healthyBackupHealth()
			tc.fail(&health)
			err := s.Read(ctx, func(tx *store.ReadTx) error {
				_, err := tx.GetExecutionAdmission(ctx, f.admission.InvocationID)
				return err
			})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("GetExecutionAdmission = %v, want %v", err, tc.wantErr)
			}
		})
	}
	health = healthyBackupHealth()
}

func TestUnattendedAdmissionWithNoBackupHealthSourceFailsClosed(t *testing.T) {
	t.Parallel()
	active := testTrustProfile(t, "owner/repo", 424242).ProfileDigest
	f := newAdmissionFixture(t, func(in *domain.ExecutionAdmissionInput) {
		in.OperatingMode = domain.ModeUnattended
		in.Capabilities = conformantCapabilities(t)
		in.TrustProfileDigest = &active
	})
	s := openWithFixture(t, f, store.Options{
		AdmissionFloors: map[domain.OperatingMode]domain.CapabilitySnapshot{
			domain.ModeUnattended: domain.NewCapabilitySnapshot(domain.CapPostExitExport),
		},
		ApprovedCredentialModes: []domain.CredentialMode{domain.CredentialSubscriptionContained},
	})
	seedTrustProfile(t, s, f.admission.Base.Repo, f.admission.Base.RepositoryID)
	if err := recordAdmission(t, s, f.admission); !errors.Is(err, domain.ErrBackupHealthUnavailable) {
		t.Fatalf("record with no backup-health source = %v, want %v",
			err, domain.ErrBackupHealthUnavailable)
	}
}

func TestListUnattendedAdmissionsEvaluatesBackupHealthOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	active := testTrustProfile(t, "owner/repo", 424242).ProfileDigest
	unattended := func(in *domain.ExecutionAdmissionInput) {
		in.OperatingMode = domain.ModeUnattended
		in.Capabilities = conformantCapabilities(t)
		in.TrustProfileDigest = &active
	}
	first := newAdmissionFixture(t, unattended)
	second := newAdmissionFixture(t, func(in *domain.ExecutionAdmissionInput) {
		unattended(in)
		in.InvocationID = "inv-2"
		in.AttemptID = "attempt-2"
		in.InputDigest = "sha256:input-2"
		in.Workspace = "ws-2"
	})
	first.poolLimit = 2
	first.run.Stages[0].Attempts = append(first.run.Stages[0].Attempts, domain.Attempt{
		ID: "attempt-2", StageID: "stage-1", Number: 2, InvocationID: "inv-2",
	})

	sourceCalls := 0
	s := openWithFixture(t, first, store.Options{
		AdmissionFloors: map[domain.OperatingMode]domain.CapabilitySnapshot{
			domain.ModeUnattended: domain.NewCapabilitySnapshot(domain.CapPostExitExport),
		},
		ApprovedCredentialModes: []domain.CredentialMode{domain.CredentialSubscriptionContained},
		BackupHealthSource: store.BackupHealthSourceFunc(func(
			context.Context, store.BackupHealthContext,
		) (domain.BackupHealth, error) {
			sourceCalls++
			return healthyBackupHealth(), nil
		}),
	})
	seedTrustProfile(t, s, first.admission.Base.Repo, first.admission.Base.RepositoryID)
	if err := recordAdmission(t, s, first.admission); err != nil {
		t.Fatalf("record first admission: %v", err)
	}
	if err := recordAdmission(t, s, second.admission); err != nil {
		t.Fatalf("record second admission: %v", err)
	}

	sourceCalls = 0
	var admissions []domain.ExecutionAdmission
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		admissions, err = tx.ListRunExecutionAdmissions(ctx, first.run.ID)
		return err
	}); err != nil {
		t.Fatalf("ListRunExecutionAdmissions: %v", err)
	}
	if len(admissions) != 2 {
		t.Fatalf("listed %d admissions, want 2", len(admissions))
	}
	if sourceCalls != 1 {
		t.Fatalf("backup-health source calls = %d, want 1 per transaction", sourceCalls)
	}
}

func TestAdmissionBoundToTheActiveTrustProfileRevision(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	active := testTrustProfile(t, "owner/repo", 424242).ProfileDigest
	f := newAdmissionFixture(t, func(in *domain.ExecutionAdmissionInput) {
		in.OperatingMode = domain.ModeUnattended
		in.Capabilities = conformantCapabilities(t)
		in.TrustProfileDigest = &active
	})
	floors := map[domain.OperatingMode]domain.CapabilitySnapshot{
		domain.ModeUnattended: domain.NewCapabilitySnapshot(domain.CapPostExitExport),
	}
	s := openWithFixture(t, f, store.Options{
		AdmissionFloors:         floors,
		ApprovedCredentialModes: []domain.CredentialMode{domain.CredentialSubscriptionContained},
		BackupHealthSource:      healthyBackupHealthSource(),
	})
	seedTrustProfile(t, s, f.admission.Base.Repo, f.admission.Base.RepositoryID)
	if err := recordAdmission(t, s, f.admission); err != nil {
		t.Fatalf("record under the active revision: %v", err)
	}
	revised, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo: f.admission.Base.Repo, RepositoryID: f.admission.Base.RepositoryID,
		PRExecution:                domain.PRExecutionAuditedSameRepo,
		CandidateAutomationChanges: domain.AutomationChangesBlocked,
		PRGitHubTokenPermissions:   domain.TokenPermissionsReadOnly,
		CommitPlan:                 domain.CommitPlanSingleCommit,
		MessageRuleset:             domain.MessageRulesetGitHub1,
		WorkflowAuditDigest:        "sha256:workflow-audit-v2",
		Review: domain.ReviewSettings{
			Mode: domain.ReviewFreesideInvoked, ConfigDigest: "sha256:review-config",
		},
	})
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile: %v", err)
	}
	if revised.ProfileDigest == active {
		t.Fatal("the revised profile must differ from the one admitted under")
	}
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordTrustProfile(ctx, revised, admissionEpoch.Add(time.Hour))
	}); err != nil {
		t.Fatalf("activate the revision: %v", err)
	}
	outcome := domain.ExecutionOutcome{
		InvocationID: f.admission.InvocationID, AdmissionID: f.admission.ID,
		Status: domain.ExecutionOutcomeLost, RecordedAt: admissionEpoch.Add(2 * time.Hour),
	}
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordExecutionOutcome(ctx, outcome)
	}); err != nil {
		t.Fatalf("record terminal outcome after policy revision: %v", err)
	}

	err = s.Read(ctx, func(tx *store.ReadTx) error {
		_, err := tx.GetExecutionAdmission(ctx, f.admission.InvocationID)
		return err
	})
	if !errors.Is(err, domain.ErrTrustProfileSuperseded) {
		t.Fatalf("read under a revised profile = %v, want %v", err, domain.ErrTrustProfileSuperseded)
	}
	err = s.Read(ctx, func(tx *store.ReadTx) error {
		admission, err := tx.GetExecutionAdmissionRecord(ctx, f.admission.InvocationID)
		if err != nil {
			return err
		}
		if admission.ID != f.admission.ID {
			t.Errorf("historical admission id = %q, want %q", admission.ID, f.admission.ID)
		}
		got, err := tx.GetExecutionOutcomeRecord(ctx, f.admission.InvocationID)
		if err != nil {
			return err
		}
		if got.Status != domain.ExecutionOutcomeLost || got.AdmissionID != f.admission.ID {
			t.Errorf("historical outcome = %#v, want lost under admission %s", got, f.admission.ID)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("read immutable terminal history under a revised profile: %v", err)
	}
}

func TestAdoptedReviewConfigurationAuthorizesAdmissionRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	active := testTrustProfile(t, "owner/repo", 424242)
	s, f, wantExport := openTrustBoundAdmission(t, active)
	revised := reviewConfigurationRevision(t, active, "sha256:review-config-v2")
	recordTrustProfileRevision(t, s, revised, admissionEpoch.Add(time.Hour))
	recordReviewConfigurationAdoption(t, s, f.run, active, revised)

	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		admission, err := tx.GetExecutionAdmission(ctx, f.admission.InvocationID)
		if err != nil {
			return err
		}
		if admission.ID != f.admission.ID {
			t.Errorf("strict admission id = %s, want %s", admission.ID, f.admission.ID)
		}
		export, err := tx.GetExecutionExport(ctx, f.admission.InvocationID)
		if err != nil {
			return err
		}
		if export != wantExport {
			t.Errorf("strict export = %#v, want %#v", export, wantExport)
		}
		historicalAdmission, err := tx.GetExecutionAdmissionRecord(ctx, f.admission.InvocationID)
		if err != nil {
			return err
		}
		historicalExport, err := tx.GetExecutionExportRecord(ctx, f.admission.InvocationID)
		if err != nil {
			return err
		}
		if historicalAdmission.ID != admission.ID ||
			historicalAdmission.TrustProfileDigest == nil ||
			*historicalAdmission.TrustProfileDigest != active.ProfileDigest ||
			historicalExport != export {
			t.Errorf("record variants changed: admission %#v/%#v, export %#v/%#v",
				historicalAdmission, admission, historicalExport, export)
		}
		return nil
	}); err != nil {
		t.Fatalf("strict reads after adoption: %v", err)
	}

	err := s.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordExecutionExport(ctx, wantExport)
	})
	if !errors.Is(err, domain.ErrTrustProfileSuperseded) {
		t.Fatalf("normal export write after adoption = %v, want %v",
			err, domain.ErrTrustProfileSuperseded)
	}
}

func TestAdmissionRejectsOutlivedReviewConfigurationAdoption(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	active := testTrustProfile(t, "owner/repo", 424242)
	s, f, _ := openTrustBoundAdmission(t, active)
	revised := reviewConfigurationRevision(t, active, "sha256:review-config-v2")
	recordTrustProfileRevision(t, s, revised, admissionEpoch.Add(time.Hour))
	recordReviewConfigurationAdoption(t, s, f.run, active, revised)
	newest := reviewConfigurationRevision(t, revised, "sha256:review-config-v3")
	recordTrustProfileRevision(t, s, newest, admissionEpoch.Add(5*time.Hour))

	for name, read := range map[string]func(*store.ReadTx) error{
		"admission": func(tx *store.ReadTx) error {
			_, err := tx.GetExecutionAdmission(ctx, f.admission.InvocationID)
			return err
		},
		"export": func(tx *store.ReadTx) error {
			_, err := tx.GetExecutionExport(ctx, f.admission.InvocationID)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			err := s.Read(ctx, read)
			if !errors.Is(err, domain.ErrTrustProfileSuperseded) {
				t.Fatalf("read after adopted profile moved on = %v, want %v",
					err, domain.ErrTrustProfileSuperseded)
			}
			if errors.Is(err, domain.ErrReviewConfigRecoveryIneffective) {
				t.Fatalf("read leaked ineffective-transition detail instead of supersession: %v", err)
			}
		})
	}
}

func TestAdmissionRejectsReviewConfigurationAdoptionForAnotherHop(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	oldest := reviewConfigurationRevision(
		t, testTrustProfile(t, "owner/repo", 424242), "sha256:review-config-v1",
	)
	s, f, _ := openTrustBoundAdmission(t, oldest)
	middle := reviewConfigurationRevision(t, oldest, "sha256:review-config-v2")
	recordTrustProfileRevision(t, s, middle, admissionEpoch.Add(time.Hour))
	newest := reviewConfigurationRevision(t, middle, "sha256:review-config-v3")
	recordTrustProfileRevision(t, s, newest, admissionEpoch.Add(2*time.Hour))
	recordReviewConfigurationAdoption(t, s, f.run, middle, newest)

	err := s.Read(ctx, func(tx *store.ReadTx) error {
		_, err := tx.GetExecutionAdmission(ctx, f.admission.InvocationID)
		return err
	})
	if !errors.Is(err, domain.ErrTrustProfileSuperseded) {
		t.Fatalf("read across an adoption for another hop = %v, want %v",
			err, domain.ErrTrustProfileSuperseded)
	}
}

func TestExecutionAdmissionMatchesTheInvocationsInputs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newAdmissionFixture(t, nil)
	s := openWithFixture(t, f, store.Options{AdmissionFloors: attendedFloors()})

	conversation := domain.ConversationID("conv-1")
	invocation, err := domain.NewAgentInvocation("inv-1", nil, &conversation, 1)
	if err != nil {
		t.Fatalf("NewAgentInvocation: %v", err)
	}
	bound, err := invocation.ComputeInputDigest()
	if err != nil {
		t.Fatalf("ComputeInputDigest: %v", err)
	}
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutConversation(ctx, domain.Conversation{
			ID: conversation, Status: domain.ConversationAwaitingAgent,
			Messages: []domain.Message{{
				ID: "msg-1", ConversationID: conversation, Sequence: 1,
				Author: domain.AuthorUser, Body: "go", CreatedAt: admissionEpoch,
			}},
		}); err != nil {
			return err
		}
		return tx.PutAgentInvocation(ctx, invocation)
	}); err != nil {
		t.Fatalf("seed invocation: %v", err)
	}

	if err := recordAdmission(t, s, f.admission); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("substituted input digest = %v, want %v", err, domain.ErrParentKeyMismatch)
	}

	matching := newAdmissionFixture(t, func(in *domain.ExecutionAdmissionInput) {
		in.InputDigest = bound
	})
	if err := recordAdmission(t, s, matching.admission); err != nil {
		t.Fatalf("admission naming the invocation's own inputs: %v", err)
	}
}

func TestExecutionAdmissionRequiresItsAttempt(t *testing.T) {
	t.Parallel()
	f := newAdmissionFixture(t, nil)
	s := openWithFixture(t, f, store.Options{AdmissionFloors: attendedFloors()})

	unknownAttempt := newAdmissionFixture(t, func(in *domain.ExecutionAdmissionInput) {
		in.InvocationID = "inv-unknown"
	})
	if err := recordAdmission(t, s, unknownAttempt.admission); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("admission for an unrecorded attempt = %v, want %v", err, domain.ErrParentKeyMismatch)
	}

	retargeted := newAdmissionFixture(t, func(in *domain.ExecutionAdmissionInput) {
		in.AttemptID = "attempt-other"
	})
	if err := recordAdmission(t, s, retargeted.admission); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("admission retargeting the attempt = %v, want %v", err, domain.ErrParentKeyMismatch)
	}

	unknownRun := newAdmissionFixture(t, func(in *domain.ExecutionAdmissionInput) {
		in.RunID = "run-unknown"
	})
	if err := recordAdmission(t, s, unknownRun.admission); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("admission for an unknown run = %v, want %v", err, store.ErrNotFound)
	}
}

func TestExecutionExportBinding(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newAdmissionFixture(t, nil)
	s := openWithFixture(t, f, store.Options{AdmissionFloors: attendedFloors()})
	if err := recordAdmission(t, s, f.admission); err != nil {
		t.Fatalf("record admission: %v", err)
	}

	evidence := domain.Digest("sha256:evidence")
	export, err := domain.NewExecutionExport(domain.ExecutionExportInput{
		InvocationID: "inv-1", AdmissionID: f.admission.ID,
		ObservedBaseSHA: f.admission.Base.BaseSHA, HeadSHA: "cafebabe",
		ManifestDigest: "sha256:manifest", EvidenceManifestDigest: &evidence,
		CommitPlanPresent: true, RecordedAt: admissionEpoch.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("NewExecutionExport: %v", err)
	}
	record := func(x domain.ExecutionExport) error {
		return s.Write(ctx, func(tx *store.WriteTx) error {
			return tx.RecordExecutionExport(ctx, x)
		})
	}
	if err := record(export); err != nil {
		t.Fatalf("record export: %v", err)
	}
	if err := record(export); err != nil {
		t.Fatalf("identical replay must converge: %v", err)
	}

	var got domain.ExecutionExport
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		got, err = tx.GetExecutionExport(ctx, "inv-1")
		return err
	}); err != nil {
		t.Fatalf("GetExecutionExport: %v", err)
	}
	if got.HeadSHA != "cafebabe" || got.EvidenceManifestDigest == nil || *got.EvidenceManifestDigest != evidence {
		t.Fatalf("round-tripped export = %+v", got)
	}

	drifted, err := domain.NewExecutionExport(domain.ExecutionExportInput{
		InvocationID: "inv-2", AdmissionID: f.admission.ID,
		ObservedBaseSHA: "0ther", HeadSHA: "cafebabe",
		ManifestDigest: "sha256:manifest", RecordedAt: admissionEpoch.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("NewExecutionExport: %v", err)
	}
	if err := record(drifted); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("export for an unadmitted invocation = %v, want %v", err, store.ErrNotFound)
	}

	baseDrift, err := domain.NewExecutionExport(domain.ExecutionExportInput{
		InvocationID: "inv-1", AdmissionID: f.admission.ID,
		ObservedBaseSHA: "0ther", HeadSHA: "cafebabe",
		ManifestDigest: "sha256:manifest", RecordedAt: admissionEpoch.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("NewExecutionExport: %v", err)
	}
	if err := record(baseDrift); !errors.Is(err, domain.ErrExportBaseMismatch) {
		t.Fatalf("export at another base = %v, want %v", err, domain.ErrExportBaseMismatch)
	}
}

func TestCurrentImportStartBindingAndConvergence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newAdmissionFixture(t, nil)
	s := openWithFixture(t, f, store.Options{AdmissionFloors: attendedFloors()})
	if err := recordAdmission(t, s, f.admission); err != nil {
		t.Fatalf("record admission: %v", err)
	}
	start := domain.CurrentImportStart{
		InvocationID: f.admission.InvocationID,
		AdmissionID:  f.admission.ID,
	}
	record := func(x domain.CurrentImportStart) error {
		return s.WriteInternal(ctx, func(tx *store.InternalTx) error {
			return tx.RecordCurrentImportStart(ctx, x)
		})
	}
	if err := record(start); err != nil {
		t.Fatalf("record current import start: %v", err)
	}
	if err := record(start); err != nil {
		t.Fatalf("identical replay must converge: %v", err)
	}
	var got domain.CurrentImportStart
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		got, err = tx.GetCurrentImportStart(ctx, f.admission.InvocationID)
		return err
	}); err != nil {
		t.Fatalf("GetCurrentImportStart: %v", err)
	}
	if got != start {
		t.Fatalf("round-tripped current import start = %+v, want %+v", got, start)
	}
	foreign := start
	foreign.AdmissionID = "sha256:other"
	if err := record(foreign); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("foreign current import start = %v, want parent mismatch", err)
	}
}

func TestExecutionOutcomeBinding(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newAdmissionFixture(t, nil)
	s := openWithFixture(t, f, store.Options{AdmissionFloors: attendedFloors()})
	if err := recordAdmission(t, s, f.admission); err != nil {
		t.Fatalf("record admission: %v", err)
	}
	outcome := domain.ExecutionOutcome{
		InvocationID: "inv-1",
		AdmissionID:  f.admission.ID,
		Status:       domain.ExecutionOutcomeFailed,
		Cause:        domain.FailureCauseUnknown,
		Summary:      "writer failed",
		RecordedAt:   admissionEpoch.Add(time.Hour),
	}
	record := func(x domain.ExecutionOutcome) error {
		return s.Write(ctx, func(tx *store.WriteTx) error {
			return tx.RecordExecutionOutcome(ctx, x)
		})
	}
	if err := record(outcome); err != nil {
		t.Fatalf("record outcome: %v", err)
	}
	if err := record(outcome); err != nil {
		t.Fatalf("identical replay must converge: %v", err)
	}
	var got domain.ExecutionOutcome
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		got, err = tx.GetExecutionOutcome(ctx, "inv-1")
		return err
	}); err != nil {
		t.Fatalf("GetExecutionOutcome: %v", err)
	}
	if got.Status != domain.ExecutionOutcomeFailed || got.Summary != "writer failed" {
		t.Fatalf("round-tripped outcome = %+v", got)
	}
	changed := outcome
	changed.Status = domain.ExecutionOutcomeCanceled
	changed.Cause = ""
	if err := record(changed); !errors.Is(err, store.ErrImmutableConflict) {
		t.Fatalf("changed outcome = %v, want immutable conflict", err)
	}
}

func TestExecutionExportAndOutcomeAreMutuallyExclusive(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name        string
		recordFirst func(
			context.Context, *store.WriteTx,
			domain.ExecutionExport, domain.ExecutionOutcome,
		) error
		recordSecond func(
			context.Context, *store.WriteTx,
			domain.ExecutionExport, domain.ExecutionOutcome,
		) error
	}{
		{
			name: "export then outcome",
			recordFirst: func(
				ctx context.Context, tx *store.WriteTx,
				export domain.ExecutionExport, _ domain.ExecutionOutcome,
			) error {
				return tx.RecordExecutionExport(ctx, export)
			},
			recordSecond: func(
				ctx context.Context, tx *store.WriteTx,
				_ domain.ExecutionExport, outcome domain.ExecutionOutcome,
			) error {
				return tx.RecordExecutionOutcome(ctx, outcome)
			},
		},
		{
			name: "outcome then export",
			recordFirst: func(
				ctx context.Context, tx *store.WriteTx,
				_ domain.ExecutionExport, outcome domain.ExecutionOutcome,
			) error {
				return tx.RecordExecutionOutcome(ctx, outcome)
			},
			recordSecond: func(
				ctx context.Context, tx *store.WriteTx,
				export domain.ExecutionExport, _ domain.ExecutionOutcome,
			) error {
				return tx.RecordExecutionExport(ctx, export)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAdmissionFixture(t, nil)
			s := openWithFixture(t, f, store.Options{AdmissionFloors: attendedFloors()})
			if err := recordAdmission(t, s, f.admission); err != nil {
				t.Fatalf("record admission: %v", err)
			}
			export, err := domain.NewExecutionExport(domain.ExecutionExportInput{
				InvocationID: "inv-1", AdmissionID: f.admission.ID,
				ObservedBaseSHA: f.admission.Base.BaseSHA, HeadSHA: "cafebabe",
				ManifestDigest: "sha256:manifest",
				RecordedAt:     admissionEpoch.Add(time.Hour),
			})
			if err != nil {
				t.Fatalf("NewExecutionExport: %v", err)
			}
			outcome := domain.ExecutionOutcome{
				InvocationID: "inv-1", AdmissionID: f.admission.ID,
				Status: domain.ExecutionOutcomeFailed, Summary: "failed",
				Cause:      domain.FailureCauseUnknown,
				RecordedAt: admissionEpoch.Add(time.Hour),
			}
			if err := s.Write(ctx, func(tx *store.WriteTx) error {
				return tc.recordFirst(ctx, tx, export, outcome)
			}); err != nil {
				t.Fatalf("record first authority: %v", err)
			}
			if err := s.Write(ctx, func(tx *store.WriteTx) error {
				return tc.recordSecond(ctx, tx, export, outcome)
			}); !errors.Is(err, store.ErrImmutableConflict) {
				t.Fatalf("record contradictory authority = %v, want immutable conflict", err)
			}
		})
	}
}

func TestRunReachesItsAdmissionAndExport(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newAdmissionFixture(t, nil)
	s := openWithFixture(t, f, store.Options{AdmissionFloors: attendedFloors()})
	if err := recordAdmission(t, s, f.admission); err != nil {
		t.Fatalf("record admission: %v", err)
	}
	export, err := domain.NewExecutionExport(domain.ExecutionExportInput{
		InvocationID: "inv-1", AdmissionID: f.admission.ID,
		ObservedBaseSHA: f.admission.Base.BaseSHA, HeadSHA: "cafebabe",
		ManifestDigest: "sha256:manifest", RecordedAt: admissionEpoch.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("NewExecutionExport: %v", err)
	}
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordExecutionExport(ctx, export)
	}); err != nil {
		t.Fatalf("record export: %v", err)
	}

	var (
		admission domain.ExecutionAdmission
		stored    domain.ExecutionExport
		attempt   domain.Attempt
	)
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		run, err := tx.GetRun(ctx, f.run.ID)
		if err != nil {
			return err
		}
		attempt = run.Stages[0].Attempts[0]
		admission, err = tx.GetExecutionAdmission(ctx, attempt.InvocationID)
		if err != nil {
			return err
		}
		stored, err = tx.GetExecutionExport(ctx, attempt.InvocationID)
		return err
	}); err != nil {
		t.Fatalf("walk the chain: %v", err)
	}

	if admission.AttemptID != attempt.ID || admission.InvocationID != attempt.InvocationID {
		t.Fatalf("admission %+v does not name the attempt the run carries (%+v)", admission, attempt)
	}
	if stored.AdmissionID != admission.ID {
		t.Fatalf("export names admission %s, the run's admission is %s", stored.AdmissionID, admission.ID)
	}
	if stored.ObservedBaseSHA != admission.Base.BaseSHA {
		t.Fatalf("export base %q, admitted base %q", stored.ObservedBaseSHA, admission.Base.BaseSHA)
	}
	if stored.HeadSHA != export.HeadSHA {
		t.Fatalf("export head %q did not round-trip (wrote %q)", stored.HeadSHA, export.HeadSHA)
	}
}

func TestExportRejectionRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newAdmissionFixture(t, nil)
	s := openWithFixture(t, f, store.Options{AdmissionFloors: attendedFloors()})
	if err := recordAdmission(t, s, f.admission); err != nil {
		t.Fatalf("record admission: %v", err)
	}

	rejection, err := domain.NewExportRejection(domain.ExportRejectionInput{
		InvocationID: "inv-1", AdmissionID: f.admission.ID,
		Findings: []domain.ExportRejectionFinding{
			{Kind: "secret", Path: "config.yaml", Rule: "aws_key", Line: 12, Detail: "match"},
			{Kind: "allowlist_violation", Path: "dist/bundle.js"},
		},
		TotalFindings: 2,
		RecordedAt:    admissionEpoch.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("NewExportRejection: %v", err)
	}
	record := func(r domain.ExportRejection) error {
		return s.Write(ctx, func(tx *store.WriteTx) error {
			return tx.RecordExportRejection(ctx, r)
		})
	}
	if err := record(rejection); err != nil {
		t.Fatalf("record rejection: %v", err)
	}
	if err := record(rejection); err != nil {
		t.Fatalf("identical replay must converge: %v", err)
	}

	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordExecutionOutcome(ctx, domain.ExecutionOutcome{
			InvocationID: "inv-1", AdmissionID: f.admission.ID,
			Status: domain.ExecutionOutcomeFailed, Summary: "rejected",
			Cause:      domain.FailureCauseUnknown,
			RecordedAt: admissionEpoch.Add(time.Hour),
		})
	}); err != nil {
		t.Fatalf("record failed outcome beside rejection: %v", err)
	}

	var got domain.ExportRejection
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		got, err = tx.GetExportRejection(ctx, "inv-1")
		return err
	}); err != nil {
		t.Fatalf("GetExportRejection: %v", err)
	}
	if len(got.Findings) != 2 || got.Findings[0].Kind != "secret" ||
		got.Findings[0].Path != "config.yaml" || got.Findings[0].Line != 12 ||
		got.Findings[1].Kind != "allowlist_violation" || got.Findings[1].Path != "dist/bundle.js" {
		t.Fatalf("round-tripped rejection = %+v", got)
	}

	diverged, err := domain.NewExportRejection(domain.ExportRejectionInput{
		InvocationID: "inv-1", AdmissionID: f.admission.ID,
		Findings:      []domain.ExportRejectionFinding{{Kind: "size_violation", Path: "big.bin"}},
		TotalFindings: 1,
		RecordedAt:    admissionEpoch.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("NewExportRejection: %v", err)
	}
	if err := record(diverged); !errors.Is(err, store.ErrImmutableConflict) {
		t.Fatalf("divergent rejection replay = %v, want %v", err, store.ErrImmutableConflict)
	}
}

func TestExportRejectionBinding(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newAdmissionFixture(t, nil)
	s := openWithFixture(t, f, store.Options{AdmissionFloors: attendedFloors()})
	if err := recordAdmission(t, s, f.admission); err != nil {
		t.Fatalf("record admission: %v", err)
	}
	record := func(r domain.ExportRejection) error {
		return s.Write(ctx, func(tx *store.WriteTx) error {
			return tx.RecordExportRejection(ctx, r)
		})
	}

	unadmitted, err := domain.NewExportRejection(domain.ExportRejectionInput{
		InvocationID: "inv-2", AdmissionID: f.admission.ID,
		Findings:      []domain.ExportRejectionFinding{{Kind: "secret", Path: "x"}},
		TotalFindings: 1,
		RecordedAt:    admissionEpoch.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("NewExportRejection: %v", err)
	}
	if err := record(unadmitted); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("rejection for an unadmitted invocation = %v, want %v", err, store.ErrNotFound)
	}

	foreign, err := domain.NewExportRejection(domain.ExportRejectionInput{
		InvocationID: "inv-1", AdmissionID: domain.Digest("sha256:" + strings.Repeat("ab", 32)),
		Findings:      []domain.ExportRejectionFinding{{Kind: "secret", Path: "x"}},
		TotalFindings: 1,
		RecordedAt:    admissionEpoch.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("NewExportRejection: %v", err)
	}
	if err := record(foreign); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("rejection naming a foreign admission = %v, want %v", err, domain.ErrParentKeyMismatch)
	}
}

func TestExportRejectionAbsent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newAdmissionFixture(t, nil)
	s := openWithFixture(t, f, store.Options{AdmissionFloors: attendedFloors()})
	if err := recordAdmission(t, s, f.admission); err != nil {
		t.Fatalf("record admission: %v", err)
	}
	err := s.Read(ctx, func(tx *store.ReadTx) error {
		_, err := tx.GetExportRejection(ctx, "inv-1")
		return err
	})
	if !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetExportRejection for an absent row = %v, want %v", err, store.ErrNotFound)
	}
}

func TestExecutionKeepsSlotUntilItsJournalCloses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newAdmissionFixture(t, nil)
	s := openWithFixture(t, f, store.Options{AdmissionFloors: attendedFloors()})
	if err := recordAdmission(t, s, f.admission); err != nil {
		t.Fatalf("record admission: %v", err)
	}
	rec := journalRecord("handoff-run")
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if _, _, err := tx.EnqueueOutbox(
			ctx, "inv-1", string(domain.AgentInvocationRequestedKind), []byte("{}"),
		); err != nil {
			return err
		}
		if err := tx.MarkOutboxDispatched(ctx, "inv-1"); err != nil {
			return err
		}
		_, err := tx.BeginLeasedHandoffJournal(ctx, rec, "auth-1", "inv-1", leaseEpoch, leaseEpoch.Add(time.Hour))
		return err
	}); err != nil {
		t.Fatalf("open handoff: %v", err)
	}
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordExecutionOutcome(ctx, domain.ExecutionOutcome{
			InvocationID: "inv-1", AdmissionID: f.admission.ID,
			Status: domain.ExecutionOutcomeFailed, Summary: "stopped",
			Cause: domain.FailureCauseUnknown, RecordedAt: admissionEpoch.Add(time.Hour),
		})
	}); err != nil {
		t.Fatalf("record outcome: %v", err)
	}
	count := func() int {
		t.Helper()
		var got int
		if err := s.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			got, err = tx.ActiveUsagePoolSlotCount(ctx, "identity:auth-1")
			return err
		}); err != nil {
			t.Fatalf("ActiveUsagePoolSlotCount: %v", err)
		}
		return got
	}
	if got := count(); got != 1 {
		t.Fatalf("slot with an open journal = %d, want 1", got)
	}
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.MarkHandoffCancellationRequested(ctx, rec.RunID); err != nil {
			return err
		}
		return tx.CloseHandoffJournal(ctx, rec.RunID, store.HandoffCanceled)
	}); err != nil {
		t.Fatalf("close journal: %v", err)
	}
	if got := count(); got != 0 {
		t.Fatalf("slot after the journal closed = %d, want 0", got)
	}
}

func TestFailedOutcomeFreesDispatchedExecutionSlot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newAdmissionFixture(t, nil)
	s := openWithFixture(t, f, store.Options{AdmissionFloors: attendedFloors()})
	if err := recordAdmission(t, s, f.admission); err != nil {
		t.Fatalf("record admission: %v", err)
	}

	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if _, _, err := tx.EnqueueOutbox(
			ctx, "inv-1", string(domain.AgentInvocationRequestedKind), []byte("{}"),
		); err != nil {
			return err
		}
		return tx.MarkOutboxDispatched(ctx, "inv-1")
	}); err != nil {
		t.Fatalf("dispatch outbox: %v", err)
	}

	count := func() int {
		t.Helper()
		var got int
		if err := s.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			got, err = tx.ActiveUsagePoolSlotCount(ctx, "identity:auth-1")
			return err
		}); err != nil {
			t.Fatalf("ActiveUsagePoolSlotCount: %v", err)
		}
		return got
	}

	if got := count(); got != 1 {
		t.Fatalf("dispatched execution count = %d, want 1", got)
	}

	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordExecutionOutcome(ctx, domain.ExecutionOutcome{
			InvocationID: "inv-1", AdmissionID: f.admission.ID,
			Status: domain.ExecutionOutcomeFailed, Summary: "recovery abandoned after grace",
			Cause:      domain.FailureCauseUnknown,
			RecordedAt: admissionEpoch.Add(time.Hour),
		})
	}); err != nil {
		t.Fatalf("record failed outcome: %v", err)
	}

	if got := count(); got != 0 {
		t.Fatalf("execution count after failed outcome = %d, want 0", got)
	}
}
