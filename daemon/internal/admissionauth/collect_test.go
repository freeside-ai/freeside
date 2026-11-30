package admissionauth_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/admissionauth"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

// collectFixture is one admitted unattended attempt, its authority, and the
// configuration the attempt's host runs now, which a test moves.
type collectFixture struct {
	authority admissionauth.Authority
	admission domain.ExecutionAdmission
	running   domain.Digest
	record    func(domain.Digest, domain.ConformanceOutcome)
}

// newCollectFixture admits an attempt of class under a passed proof of
// configuration 1, on a host of its own for an uncordoned class. Its spec and
// marker authenticate, so a refusal is the configuration's.
func newCollectFixture(t *testing.T, class domain.RunnerBackendClass) *collectFixture {
	t.Helper()
	ctx := t.Context()
	healthy := domain.BackupHealth{
		Encryption: domain.BackupHealthHealthy, CheckpointCurrency: domain.BackupHealthHealthy,
		ArtifactClosure: domain.BackupHealthHealthy, RestoreTestAge: domain.BackupHealthHealthy,
	}
	fixture := admissionauth.NewSubmissionFixture(t, store.Options{
		AdmissionFloors: map[domain.OperatingMode]domain.CapabilitySnapshot{
			domain.ModeUnattended: domain.NewCapabilitySnapshot(domain.CapPostExitExport),
		},
		ApprovedCredentialModes: []domain.CredentialMode{domain.CredentialSubscriptionContained},
		BackupHealthSource: store.BackupHealthSourceFunc(func(context.Context, store.BackupHealthContext) (domain.BackupHealth, error) {
			return healthy, nil
		}),
	})
	st := fixture.Store
	production := fixture.SubmitProduction(t, "collect-production", engine.ProductionPublication{
		Title: "Collect the run", Body: "## Why\n\nCollect completed work.\n",
		CommitAuthor: engine.ProductionCommitAuthor{AppSlug: "freeside-test", BotUserID: 12345},
	})
	profile, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo: "example/repo", RepositoryID: 44,
		PRExecution: domain.PRExecutionAuditedSameRepo, CandidateAutomationChanges: domain.AutomationChangesBlocked,
		PRGitHubTokenPermissions: domain.TokenPermissionsReadOnly, CommitPlan: domain.CommitPlanSingleCommit,
		MessageRuleset: domain.MessageRulesetGitHub1, WorkflowAuditDigest: "sha256:workflow-audit",
		Review: domain.ReviewSettings{Mode: domain.ReviewFreesideInvoked, ConfigDigest: "sha256:review"},
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 9, 9, 12, 0, 0, 0, time.UTC)
	f := &collectFixture{running: configurationDigest("1")}
	egress, host := domain.EgressProviderOnly, domain.DaemonHostID
	if class != domain.BackendFreshVMReadOnlyVolumeHandoff {
		egress = domain.EgressHostOpen
	}
	if class.Uncordoned() {
		host = "studio"
	}
	capabilities, ok := domain.ProvableCapabilities(class)
	if !ok {
		t.Fatalf("no capabilities for %s", class)
	}
	f.record = func(digest domain.Digest, outcome domain.ConformanceOutcome) {
		t.Helper()
		proved := capabilities
		if outcome != domain.ConformancePassed {
			proved = nil
		}
		record, err := domain.NewBackendConformance(domain.BackendConformanceInput{
			Backend: class, Outcome: outcome, ConfigurationDigest: digest, Capabilities: proved, ProvedAt: now,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
			_, err := tx.RecordBackendConformance(ctx, host, record)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	account := "runner"
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		if host == domain.DaemonHostID {
			return nil
		}
		return tx.AddExecutionHost(ctx, domain.ExecutionHost{
			ID: host, Name: string(host), RunAccount: domain.HostRunAccount{Name: &account},
			Reach:      &domain.HostReach{Address: "studio.local", HostKey: "ssh-ed25519 AAAAstudio"},
			Conditions: []domain.HostObservedCondition{},
		})
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.RecordInactiveTrustProfile(ctx, profile, now); err != nil {
			return err
		}
		return tx.ActivateTrustProfile(ctx, profile.Repo, profile.ProfileDigest, now)
	}); err != nil {
		t.Fatal(err)
	}
	f.record(f.running, domain.ConformancePassed)
	identity := domain.AuthIdentity{
		ID: "collect-auth", Provider: "claude", AuthStoreMutationLease: true,
		Interim: domain.InterimClientFacts{AuthStoreVolume: "test-volume", RefreshStrategy: domain.RefreshOnDemand},
	}
	run := production.Run
	var inputDigest domain.Digest
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		invocation, err := tx.GetAgentInvocation(ctx, production.InvocationID)
		if err != nil {
			return err
		}
		inputDigest, err = invocation.ComputeInputDigest()
		return err
	}); err != nil {
		t.Fatal(err)
	}
	attempt := domain.Attempt{ID: "collect-attempt", StageID: production.StageID, Number: 1, InvocationID: production.InvocationID}
	run.Stages[0].Attempts = []domain.Attempt{attempt}
	f.admission, err = domain.NewExecutionAdmission(domain.ExecutionAdmissionInput{
		InvocationID: production.InvocationID, RunID: run.ID, StageID: production.StageID, AttemptID: attempt.ID,
		Backend: string(class), BackendConfigurationDigest: f.running,
		Capabilities: capabilities, OperatingMode: domain.ModeUnattended,
		CredentialMode: domain.CredentialSubscriptionContained,
		EgressProfile:  egress, TrustProfileDigest: &profile.ProfileDigest, ExecutionHostID: host,
		ImageRef:   domain.ImageRef("example/agent@sha256:" + strings.Repeat("a", 64)),
		SpecDigest: run.SpecDigest, PolicyDigest: run.PolicyDigest, InputDigest: inputDigest,
		Base: domain.BaseRevision{
			Repo: profile.Repo, RepositoryID: profile.RepositoryID, BaseRef: "main", BaseSHA: strings.Repeat("b", 40),
		},
		Workspace: "test-workspace", AuthIdentityID: &identity.ID, AdmittedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutRun(ctx, run); err != nil {
			return err
		}
		if err := tx.RecordAuthIdentity(ctx, identity, now); err != nil {
			return err
		}
		return tx.RecordExecutionAdmission(ctx, f.admission)
	}); err != nil {
		t.Fatal(err)
	}
	f.authority = admissionauth.Authority{
		Store: st, Blobs: fixture.Blobs, Projects: projectPaths(f.admission.Base, "daemon/**"),
		CommitAuthors: &admissionauth.CountingCommitAuthorResolver{
			Identity: publish.AppBotIdentity{AppSlug: "freeside-test", BotUserID: 12345},
		},
		BackendConfigurationDigestFor: func(asked domain.ExecutionHostID, askedClass domain.RunnerBackendClass, _ string) domain.Digest {
			if asked != host || askedClass != class {
				return configurationDigest("9")
			}
			return f.running
		},
	}
	return f
}

func configurationDigest(digit string) domain.Digest {
	return domain.Digest("sha256:" + strings.Repeat(digit, 64))
}

// TestCollectAuthority is #3855's gate: once the admitted configuration is no
// longer the one its host runs, a started cordoned run's end is read on the
// new configuration's own proof, while nothing starts on it, and every other
// class keeps the exact check.
func TestCollectAuthority(t *testing.T) {
	t.Parallel()
	replaced := configurationDigest("2")
	proved := func(f *collectFixture) {
		f.running = replaced
		f.record(replaced, domain.ConformancePassed)
	}
	cases := map[string]struct {
		class   domain.RunnerBackendClass
		prepare func(*collectFixture)
		spec    func(*exec.StartSpec)
		collect error
		start   error
	}{
		"the admitted build": {
			class: domain.BackendCordonedHostProcess, prepare: func(*collectFixture) {},
		},
		"a replaced build with its own proof": {
			class: domain.BackendCordonedHostProcess, prepare: proved,
			start: domain.ErrAdmissionConfigurationMismatch,
		},
		"a replaced build with no proof yet": {
			class:   domain.BackendCordonedHostProcess,
			prepare: func(f *collectFixture) { f.running = replaced },
			collect: store.ErrBackendNotConformant,
			start:   domain.ErrAdmissionConfigurationMismatch,
		},
		"a host that names no configuration": {
			class:   domain.BackendCordonedHostProcess,
			prepare: func(f *collectFixture) { f.running = "" },
			collect: domain.ErrAdmissionConfigurationMismatch,
			start:   domain.ErrAdmissionConfigurationMismatch,
		},
		"no configurations composed": {
			class:   domain.BackendCordonedHostProcess,
			prepare: func(f *collectFixture) { f.authority.BackendConfigurationDigestFor = nil },
			collect: domain.ErrAdmissionConfigurationMismatch,
			start:   domain.ErrAdmissionConfigurationMismatch,
		},
		"a failed proof of the admitted configuration": {
			class: domain.BackendCordonedHostProcess,
			prepare: func(f *collectFixture) {
				proved(f)
				f.record(f.admission.BackendConfigurationDigest, domain.ConformanceFailed)
			},
			collect: store.ErrBackendNotConformant,
			start:   domain.ErrAdmissionConfigurationMismatch,
		},
		"a spec the admission doesn't carry": {
			class: domain.BackendCordonedHostProcess, prepare: proved,
			spec:    func(spec *exec.StartSpec) { spec.ExecutionHostID = "studio" },
			collect: domain.ErrParentKeyMismatch,
			start:   domain.ErrAdmissionConfigurationMismatch,
		},
		"a ward run": {
			class: domain.BackendFreshVMReadOnlyVolumeHandoff, prepare: proved,
			collect: domain.ErrAdmissionConfigurationMismatch,
			start:   domain.ErrAdmissionConfigurationMismatch,
		},
		"an uncordoned run": {
			class: domain.BackendUncordonedSimulatorHostProcess, prepare: proved,
			collect: domain.ErrAdmissionConfigurationMismatch,
			start:   domain.ErrAdmissionConfigurationMismatch,
		},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newCollectFixture(t, test.class)
			test.prepare(f)
			spec := exec.StartSpecFromAdmission(f.admission)
			if test.spec != nil {
				test.spec(&spec)
			}
			id := f.admission.InvocationID
			if err := f.authority.AuthenticateCollect(t.Context(), id, spec); !errors.Is(err, test.collect) {
				t.Errorf("collect = %v, want %v", err, test.collect)
			}
			if err := f.authority.AuthenticateStart(t.Context(), id, spec); !errors.Is(err, test.start) {
				t.Errorf("start = %v, want %v", err, test.start)
			}
		})
	}
}
