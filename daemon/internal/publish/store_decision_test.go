package publish_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/publicationrecord"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func TestPublisherRejectsNonAtomicStoreAdapterWiring(t *testing.T) {
	t.Parallel()
	first, second := newTestStore(t), newTestStore(t)
	ledger, err := publish.NewStoreLedger(first)
	if err != nil {
		t.Fatal(err)
	}
	firstTrust, err := publish.NewStoreTrustSource(first)
	if err != nil {
		t.Fatal(err)
	}
	secondTrust, err := publish.NewStoreTrustSource(second)
	if err != nil {
		t.Fatal(err)
	}
	authz, err := publish.NewStoreAuthorizationSource(first)
	if err != nil {
		t.Fatal(err)
	}
	gh := newFakeGitHub(t)
	server := gh.server()
	tests := []struct {
		name  string
		trust publish.TrustSource
		authz publish.AuthorizationSource
		want  string
	}{
		{"different stores", secondTrust, authz, "must share one store"},
		{"mixed adapters", firstTrust, conformantAuthz(t), "cannot compose atomically"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := publish.NewPublisher(testTokenSource(), server.Client(), server.URL, fixedWorkflowAuditor{}, ledger, tt.trust, tt.authz)
			_, err := p.Publish(t.Context(), publish.Candidate{}, nil)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want %q", err, tt.want)
			}
		})
	}
	if requests := gh.requestLog(); len(requests) != 0 {
		t.Fatalf("invalid wiring reached forge: %v", requests)
	}
}

type fixedWorkflowAuditor struct {
	audit domain.WorkflowAudit
	err   error
}

func (a fixedWorkflowAuditor) Audit(context.Context, string, string) (domain.WorkflowAudit, error) {
	return a.audit, a.err
}

func (fixedWorkflowAuditor) AuditDefaultBranch(context.Context, string, string, string) (*domain.WorkflowAudit, error) {
	return nil, nil
}

func (a fixedWorkflowAuditor) AuditCandidateBase(_ context.Context, _, ref, sha, _ string) (domain.WorkflowAudit, error) {
	a.audit.AuditedRef, a.audit.AuditedCommitSHA = ref, sha
	return a.audit, a.err
}

type twoTreeAuditor struct {
	fixedWorkflowAuditor
	base          domain.WorkflowAudit
	err           error
	defaultBranch *domain.WorkflowAudit
}

func (a twoTreeAuditor) AuditDefaultBranch(context.Context, string, string, string) (*domain.WorkflowAudit, error) {
	return a.defaultBranch, nil
}

func (a twoTreeAuditor) AuditCandidateBase(_ context.Context, repo, ref, sha, _ string) (domain.WorkflowAudit, error) {
	if repo != testTrustRepo || ref != "main" || sha != testBaseSHA {
		return domain.WorkflowAudit{}, errors.New("wrong candidate base")
	}
	return a.base, a.err
}

func (a twoTreeAuditor) LastCommitTouching(_ context.Context, _, path, sha string) (string, error) {
	if sha != testBaseSHA || path != ".github/workflows/deploy.yml" {
		return "", errors.New("wrong workflow history")
	}
	return testBaseSHA, nil
}

func TestPublicationRechecksAuthorizedWorkflowTree(t *testing.T) {
	t.Parallel()
	unreadable := errors.New("base tree unreadable")
	for _, operation := range []string{"prepare", "repair"} {
		for _, scenario := range []string{"crossing", "different default", "unreadable", "wrong commit", "safe"} {
			t.Run(operation+"/"+scenario, func(t *testing.T) {
				t.Parallel()
				s := newExecutionBoundStore(t, executionChainOptions{})
				seedDecisionRecords(t, s)
				c := testCandidate(t)
				c.RunID = "run-base-audit"
				sealMovedHandoff(t, s, &c, func(*domain.BaseRevision) {})
				gh := newFakeGitHub(t)
				a := twoTreeAuditor{fixedWorkflowAuditor: fixedWorkflowAuditor{audit: ordinaryWorkflowChangeAudit(t)}, base: executionWorkflowAudit(t)}
				a.audit.AuditedCommitSHA = testOtherSHA
				a.base.AuditedRef = c.BaseRef
				seedReviewedAudit(t, s, testWorkflowAudit(t))
				switch scenario {
				case "different default":
					a.audit.AuditedCommitSHA = testBaseSHA
					other := testWorkflowAudit(t)
					other.AuditedRef, other.OIDCAvailable = "trunk", true
					a.defaultBranch = &other
				case "crossing":
					a.base.OIDCAvailable = true
					a.base.PrivilegeSources = []domain.PrivilegeSource{{Axis: domain.PrivilegeAxisOIDC, Workflow: ".github/workflows/deploy.yml", Job: "release"}}
				case "unreadable":
					a.err = unreadable
				case "wrong commit":
					a.base.AuditedCommitSHA = testOtherSHA
				}
				p := storeBackedPublisher(t, s, gh, a)
				var err error
				if operation == "prepare" {
					_, err = p.Publish(t.Context(), c, testApprovedRecipes())
				} else {
					seedRepairIntent(t, s, c)
					id, outcome := testCandidateIdentity(t), fixtureOutcome()
					outcome.Branch = id.BranchName()
					gh.prs = append(gh.prs, fakePR{Number: outcome.PRNumber, State: "open", Title: c.Title, Body: id.Marker(), HeadRef: outcome.Branch, HeadSHA: c.HeadSHA})
					err = p.ConvergeOutcome(t.Context(), c, testApprovedRecipes(), id, outcome)
				}
				if scenario == "safe" {
					if err != nil || len(gh.writeRequests()) == 0 {
						t.Fatalf("safe trees: writes %v, error %v", gh.writeRequests(), err)
					}
					return
				}
				if err == nil || len(gh.writeRequests()) != 0 {
					t.Fatalf("unsafe trees: writes %v, error %v", gh.writeRequests(), err)
				}
				if scenario == "different default" && !errors.Is(err, publish.ErrTrustProfileDrift) {
					t.Fatalf("missed default branch crossing: %v", err)
				}
				if scenario == "crossing" {
					var crossing *domain.TrustDriftError
					if !errors.As(err, &crossing) || crossing.Axis != "oidc" || crossing.Job != "release" || crossing.Commit != testBaseSHA {
						t.Fatalf("wrong crossing: %v", err)
					}
				}
				if scenario == "unreadable" && !errors.Is(err, unreadable) {
					t.Fatalf("lost base read failure: %v", err)
				}
			})
		}
	}
}

func storeBackedPublisher(t *testing.T, s *store.Store, gh *fakeGitHub, auditor publish.WorkflowAuditor) *publish.Publisher {
	t.Helper()
	ledger, err := publish.NewStoreLedger(s)
	if err != nil {
		t.Fatal(err)
	}
	trust, err := publish.NewStoreTrustSource(s)
	if err != nil {
		t.Fatal(err)
	}
	authz, err := publish.NewStoreAuthorizationSource(s)
	if err != nil {
		t.Fatal(err)
	}
	server := gh.server()
	return publish.NewPublisher(testTokenSource(), server.Client(), server.URL, auditor, ledger, trust, authz)
}

func seedDecisionRecords(t *testing.T, s *store.Store) {
	t.Helper()
	profile := testTrustProfile(t)
	auth := testCandidateAuthorization(t)
	if err := s.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		if err := tx.RecordTrustProfile(t.Context(), profile, auth.CreatedAt); err != nil {
			return err
		}
		return tx.RecordCandidateAuthorization(t.Context(), auth)
	}); err != nil {
		t.Fatalf("seed decision records: %v", err)
	}
}

func executionWorkflowAudit(t *testing.T) domain.WorkflowAudit {
	t.Helper()
	audit := testWorkflowAudit(t)
	audit.AuditedCommitSHA = testBaseSHA
	return audit
}

const testProducingInvocationID = domain.InvocationID("inv-producing-0001")

type executionChainOptions struct {
	reservationRunID domain.RunID
	repo             string
	repositoryID     int64
	baseRef          string
	baseSHA          string
	exportHead       *string
	omitReservation  bool
	attended         bool
	productionID     bool
}

const testBackendConfigurationDigest = domain.Digest(
	"sha256:1111111111111111111111111111111111111111111111111111111111111111",
)

func executionStoreOptions() store.Options {
	return store.Options{
		ApprovedRecipes: testApprovedRecipes(),
		AdmissionFloors: map[domain.OperatingMode]domain.CapabilitySnapshot{
			domain.ModeAttendedDev: domain.NewCapabilitySnapshot(domain.CapPostExitExport),
			domain.ModeUnattended:  domain.NewCapabilitySnapshot(domain.CapPostExitExport),
		},
		ApprovedCredentialModes: []domain.CredentialMode{
			domain.CredentialSubscriptionContained,
		},
		BackupHealthSource: store.BackupHealthSourceFunc(func(
			context.Context,
			store.BackupHealthContext,
		) (domain.BackupHealth, error) {
			return domain.BackupHealth{
				Encryption:         domain.BackupHealthHealthy,
				CheckpointCurrency: domain.BackupHealthHealthy,
				ArtifactClosure:    domain.BackupHealthHealthy,
				RestoreTestAge:     domain.BackupHealthHealthy,
			}, nil
		}),
	}
}

func testExecutionCapabilities(t *testing.T) domain.CapabilitySnapshot {
	t.Helper()
	capabilities, ok := domain.ProvableCapabilities(
		domain.BackendFreshVMReadOnlyVolumeHandoff,
	)
	if !ok {
		t.Fatal("fresh-vm backend has no provable capability ceiling")
	}
	return capabilities
}

func newExecutionBoundStore(t *testing.T, opts executionChainOptions) *store.Store {
	t.Helper()
	return newExecutionBoundStoreAt(t, filepath.Join(t.TempDir(), "store.db"), opts)
}

func newExecutionBoundStoreAt(
	t *testing.T, path string, opts executionChainOptions,
) *store.Store {
	t.Helper()
	return storetest.Open(t, path, executionStoreOptions())
}

func seedExecutionPublicationChain(
	t *testing.T,
	s *store.Store,
	opts executionChainOptions,
) publish.Reservation {
	t.Helper()
	ctx := t.Context()
	run := domain.Run{
		ID: "run-0001", ProjectID: "project-0001",
		SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy",
		Stages: []domain.Stage{{
			ID: "implement-run-0001", RunID: "run-0001", Name: "implement",
			Attempts: []domain.Attempt{{
				ID: "attempt-producing-0001", StageID: "implement-run-0001",
				Number: 1, InvocationID: testProducingInvocationID,
			}},
		}},
	}
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		return tx.PutRun(ctx, run)
	}); err != nil {
		t.Fatalf("seed producing run: %v", err)
	}

	identity := domain.AuthIdentity{
		ID: "auth-producing-0001", Provider: "claude",
		AuthStoreMutationLease: true,
		Interim:                domain.InterimClientFacts{AuthStoreVolume: "provider-cred", RefreshStrategy: domain.RefreshOnDemand},
	}
	identityID := identity.ID
	if opts.repo == "" {
		opts.repo = "freeside-ai/evidence-repo"
	}
	if opts.baseRef == "" {
		opts.baseRef = "main"
	}
	if opts.repositoryID == 0 {
		opts.repositoryID = fixtureRepositoryID
	}
	if opts.baseSHA == "" {
		opts.baseSHA = testBaseSHA
	}
	operatingMode := domain.ModeUnattended
	capabilities := testExecutionCapabilities(t)
	backendConfigurationDigest := testBackendConfigurationDigest
	sourceProfile := trustProfileForRepoID(t, opts.repo, opts.repositoryID)
	trustProfileDigest := sourceProfile.ProfileDigest
	trustProfileBinding := &trustProfileDigest
	if opts.attended {
		operatingMode = domain.ModeAttendedDev
		capabilities = domain.NewCapabilitySnapshot(
			domain.CapDetachableWorkspace,
			domain.CapPostExitExport,
		)
		backendConfigurationDigest = ""
		trustProfileBinding = nil
	}
	admission, err := domain.NewExecutionAdmission(domain.ExecutionAdmissionInput{
		InvocationID:               testProducingInvocationID,
		RunID:                      run.ID,
		StageID:                    run.Stages[0].ID,
		AttemptID:                  run.Stages[0].Attempts[0].ID,
		Backend:                    string(domain.BackendFreshVMReadOnlyVolumeHandoff),
		Capabilities:               capabilities,
		BackendConfigurationDigest: backendConfigurationDigest,
		OperatingMode:              operatingMode,
		CredentialMode:             domain.CredentialSubscriptionContained,
		EgressProfile:              domain.EgressProviderOnly,
		ImageRef: new(domain.ImageRef(
			"ghcr.io/freeside-ai/agent@sha256:" + strings.Repeat("ab", 32)),
		),
		SpecDigest: run.SpecDigest, PolicyDigest: run.PolicyDigest,
		InputDigest: "sha256:input",
		Base: domain.BaseRevision{
			Repo: opts.repo, RepositoryID: opts.repositoryID,
			BaseRef: opts.baseRef, BaseSHA: opts.baseSHA,
		},
		Workspace:          "workspace-producing-0001",
		AuthIdentityID:     &identityID,
		TrustProfileDigest: trustProfileBinding,
		AdmittedAt:         fixtureTime,
	})
	if err != nil {
		t.Fatalf("NewExecutionAdmission: %v", err)
	}
	if opts.reservationRunID == "" {
		opts.reservationRunID = run.ID
	}
	reservationID := domain.InvocationID("inv-0001")
	if opts.productionID {
		reservationID = domain.ProductionPublicationInvocationID(opts.reservationRunID)
	}
	reservation, err := publish.NewReservation(reservationID, opts.reservationRunID)
	if err != nil {
		t.Fatalf("NewReservation: %v", err)
	}
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		conformance, err := domain.NewBackendConformance(
			domain.BackendConformanceInput{
				Backend:             domain.BackendFreshVMReadOnlyVolumeHandoff,
				Outcome:             domain.ConformancePassed,
				ConfigurationDigest: testBackendConfigurationDigest,
				Capabilities:        testExecutionCapabilities(t),
				ProvedAt:            fixtureTime.Add(-time.Minute),
			},
		)
		if err != nil {
			return err
		}
		if _, err := tx.RecordBackendConformance(ctx, domain.DaemonHostID, conformance); err != nil {
			return err
		}
		if !opts.attended {
			if err := tx.RecordTrustProfile(
				ctx, sourceProfile, fixtureTime.Add(-2*time.Minute),
			); err != nil {
				return err
			}
		}
		if err := tx.RecordAuthIdentity(ctx, identity, fixtureTime); err != nil {
			return err
		}
		if err := tx.RecordExecutionAdmission(ctx, admission); err != nil {
			return err
		}
		if opts.exportHead != nil {
			export, err := domain.NewExecutionExport(domain.ExecutionExportInput{
				InvocationID:    testProducingInvocationID,
				AdmissionID:     admission.ID,
				ObservedBaseSHA: admission.Base.BaseSHA,
				HeadSHA:         *opts.exportHead,
				ManifestDigest:  "sha256:manifest",
				RecordedAt:      fixtureTime.Add(time.Minute),
			})
			if err != nil {
				return err
			}
			if err := tx.RecordExecutionExport(ctx, export); err != nil {
				return err
			}
		}
		currentProfile := testTrustProfile(t)
		if !opts.attended &&
			sourceProfile.Repo == currentProfile.Repo &&
			sourceProfile.ProfileDigest != currentProfile.ProfileDigest {
			if err := tx.ActivateTrustProfile(
				ctx, currentProfile.Repo, currentProfile.ProfileDigest,
				fixtureTime.Add(2*time.Minute),
			); err != nil {
				return err
			}
		}
		if opts.omitReservation {
			return nil
		}
		return publish.ClaimInvocation(ctx, tx, reservation)
	}); err != nil {
		t.Fatalf("seed execution publication chain: %v", err)
	}
	return reservation
}

func assertDecisionRows(t *testing.T, s *store.Store, wantAudits, wantIntents int) {
	t.Helper()
	if err := s.Read(t.Context(), func(tx *store.ReadTx) error {
		audits, err := tx.ListWorkflowAudits(t.Context(), testTrustRepo)
		if err != nil {
			return err
		}
		decisionAudits := 0
		for _, audit := range audits {
			if audit.Audit.AuditedRef == "" {
				decisionAudits++
			}
		}
		if decisionAudits != wantAudits {
			t.Errorf("workflow audits = %d, want %d", decisionAudits, wantAudits)
		}
		intents, err := tx.ListPendingOutbox(t.Context(), publish.IntentKindPublication)
		if err != nil {
			return err
		}
		if len(intents) != wantIntents {
			t.Errorf("pending intents = %d, want %d", len(intents), wantIntents)
		}
		return nil
	}); err != nil {
		t.Fatalf("read decision rows: %v", err)
	}
}

func TestStorePublicationDecisionRecordsDriftedAuditWithoutIntent(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedDecisionRecords(t, s)
	audit := testWorkflowAudit(t)
	audit.OIDCAvailable = true
	gh := newFakeGitHub(t)
	p := storeBackedPublisher(t, s, gh, fixedWorkflowAuditor{audit: audit})

	_, err := p.Publish(t.Context(), testCandidate(t), testApprovedRecipes())
	if !errors.Is(err, publish.ErrTrustProfileDrift) {
		t.Fatalf("Publish error = %v, want ErrTrustProfileDrift", err)
	}
	assertDecisionRows(t, s, 1, 0)
	if requests := gh.requestLog(); len(requests) != 0 {
		t.Fatalf("drifted decision reached forge: %v", requests)
	}
}

func TestStorePublicationDecisionPublishesAWorkflowChangeInsideTheLimits(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedDecisionRecords(t, s)
	seedReviewedAudit(t, s, testWorkflowAudit(t))
	audit := ordinaryWorkflowChangeAudit(t)
	if audit.WorkflowAuditDigest == testTrustProfile(t).WorkflowAuditDigest {
		t.Fatal("fixture audit must differ from the reviewed audit")
	}
	gh := newFakeGitHub(t)
	p := storeBackedPublisher(t, s, gh, fixedWorkflowAuditor{audit: audit})

	if _, err := p.Publish(t.Context(), testCandidate(t), testApprovedRecipes()); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	assertDecisionRows(t, s, 2, 1)
}

func seedReviewedAudit(t *testing.T, s *store.Store, audit domain.WorkflowAudit) {
	t.Helper()
	if err := s.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		_, err := tx.RecordWorkflowAudit(t.Context(), audit)
		return err
	}); err != nil {
		t.Fatalf("seed reviewed workflow audit: %v", err)
	}
}

func TestStorePublicationDecisionCommitsFreshAuditWithIntent(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedDecisionRecords(t, s)
	gh := newFakeGitHub(t)
	p := storeBackedPublisher(t, s, gh, fixedWorkflowAuditor{audit: testWorkflowAudit(t)})

	candidate := testCandidate(t)
	if _, err := p.Publish(t.Context(), candidate, testApprovedRecipes()); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	assertDecisionRows(t, s, 1, 1)
	writesBeforeRetry := len(gh.writeRequests())
	if _, err := p.Publish(t.Context(), candidate, testApprovedRecipes()); err != nil {
		t.Fatalf("Publish committed history-free retry: %v", err)
	}
	if writes := gh.writeRequests(); len(writes) != writesBeforeRetry {
		t.Fatalf("committed history-free retry duplicated a forge effect: %v", writes)
	}
}

func TestPublishThenConvergeSaysTheSameAboutCI(t *testing.T) {
	t.Parallel()
	found, none := true, false
	for name, tt := range map[string]struct {
		checks *bool
		said   bool
	}{
		"no CI": {&none, true}, "CI": {&found, false}, "CI not read": {nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newTestStore(t)
			seedDecisionRecords(t, s)
			audit := testWorkflowAudit(t)
			audit.PullRequestChecks = tt.checks
			gh := newFakeGitHub(t)
			p := storeBackedPublisher(t, s, gh, fixedWorkflowAuditor{audit: audit})
			candidate := testCandidate(t)
			published, err := p.Publish(t.Context(), candidate, testApprovedRecipes())
			if err != nil {
				t.Fatalf("Publish: %v", err)
			}
			if got := strings.Contains(gh.prs[0].Body, "Freeside found no CI for this repository"); got != tt.said {
				t.Fatalf("body says no CI was found = %t, want %t:\n%s", got, tt.said, gh.prs[0].Body)
			}
			outcome := fixtureOutcome()
			outcome.Branch, outcome.PRNumber = published.Branch, published.PRNumber
			writes := len(gh.writeRequests())
			if err := p.ConvergeOutcome(
				t.Context(), candidate, testApprovedRecipes(), published.Identity, outcome,
			); err != nil {
				t.Fatalf("ConvergeOutcome: %v", err)
			}
			if after := gh.writeRequests(); len(after) != writes {
				t.Fatalf("convergence repaired an unchanged body: %v", after[writes:])
			}
		})
	}
}

func TestConvergeTakesTheCILineFromTheNewestAudit(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedDecisionRecords(t, s)
	found, none := true, false
	reviewed := testWorkflowAudit(t)
	reviewed.PullRequestChecks = &found
	seedReviewedAudit(t, s, reviewed)
	fresh := ordinaryWorkflowChangeAudit(t)
	fresh.PullRequestChecks = &none
	if fresh.WorkflowAuditDigest == reviewed.WorkflowAuditDigest {
		t.Fatal("fixture audit must differ from the reviewed audit")
	}
	gh := newFakeGitHub(t)
	p := storeBackedPublisher(t, s, gh, fixedWorkflowAuditor{audit: fresh})
	candidate := testCandidate(t)
	published, err := p.Publish(t.Context(), candidate, testApprovedRecipes())
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	outcome := fixtureOutcome()
	outcome.Branch, outcome.PRNumber = published.Branch, published.PRNumber
	writes := len(gh.writeRequests())
	if err := p.ConvergeOutcome(
		t.Context(), candidate, testApprovedRecipes(), published.Identity, outcome,
	); err != nil {
		t.Fatalf("ConvergeOutcome: %v", err)
	}
	if after := gh.writeRequests(); len(after) != writes {
		t.Fatalf("convergence rewrote the CI line from the reviewed audit: %v", after[writes:])
	}
}

func TestPublishExecutionHoldsSourceHeadAgainstRecordedExport(t *testing.T) {
	t.Parallel()
	matchingHead := testHeadSHA
	mismatchingHead := testOtherSHA
	tests := []struct {
		name    string
		source  executionChainOptions
		wantErr error
	}{
		{name: "matching", source: executionChainOptions{exportHead: &matchingHead}},
		{
			name:    "mismatching",
			source:  executionChainOptions{exportHead: &mismatchingHead},
			wantErr: publish.ErrExecutionExportHeadMismatch,
		},
		{
			name:    "missing export",
			wantErr: publish.ErrExecutionExportMissing,
		},
		{
			name: "missing publication reservation",
			source: executionChainOptions{
				exportHead: &matchingHead, omitReservation: true,
			},
			wantErr: publish.ErrInvocationReserved,
		},
		{
			name: "attended producing execution",
			source: executionChainOptions{
				exportHead: &matchingHead, attended: true,
			},
			wantErr: publish.ErrUnauthorizedPublication,
		},
		{
			name: "producing invocation from another run",
			source: executionChainOptions{
				reservationRunID: "run-other", exportHead: &matchingHead,
			},
			wantErr: domain.ErrParentKeyMismatch,
		},
		{
			name: "producing invocation from another repository",
			source: executionChainOptions{
				repo: "freeside-ai/other", exportHead: &matchingHead,
			},
			wantErr: domain.ErrParentKeyMismatch,
		},
		{
			name: "producing invocation from transferred repository name",
			source: executionChainOptions{
				repositoryID: fixtureRepositoryID + 1, exportHead: &matchingHead,
			},
			wantErr: domain.ErrParentKeyMismatch,
		},
		{
			name: "producing invocation from another base ref",
			source: executionChainOptions{
				baseRef: "release", exportHead: &matchingHead,
			},
			wantErr: domain.ErrParentKeyMismatch,
		},
		{
			name: "producing invocation from another base commit",
			source: executionChainOptions{
				baseSHA: testOtherSHA, exportHead: &matchingHead,
			},
			wantErr: domain.ErrParentKeyMismatch,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newExecutionBoundStore(t, tt.source)
			seedDecisionRecords(t, s)
			reservation := seedExecutionPublicationChain(t, s, tt.source)
			gh := newFakeGitHub(t)
			p := storeBackedPublisher(
				t, s, gh, fixedWorkflowAuditor{audit: executionWorkflowAudit(t)},
			)
			candidate := testCandidate(t)
			candidate.RunID = reservation.RunID
			withTestHandoff(t, s, &candidate)

			result, err := p.PublishExecution(
				t.Context(),
				publish.ExecutionCandidate{
					Candidate:             candidate,
					ProducingInvocationID: testProducingInvocationID,
				},
				testApprovedRecipes(),
			)
			if tt.wantErr == nil {
				if err != nil {
					t.Fatalf("PublishExecution: %v", err)
				}
				if !result.PRCreated || result.PRNumber == 0 {
					t.Fatalf("PublishExecution result = %+v, want created PR", result)
				}
				assertDecisionRows(t, s, 1, 1)
				key, err := reservation.Key()
				if err != nil {
					t.Fatal(err)
				}
				if err := s.Read(t.Context(), func(tx *store.ReadTx) error {
					entry, err := tx.GetOutbox(t.Context(), key)
					if err != nil {
						return err
					}
					intent, err := publish.DecodeIntent(entry.Payload)
					if err != nil {
						return err
					}
					if entry.Kind != publish.IntentKindPublication ||
						intent.InvocationID != candidate.InvocationID ||
						intent.SourceHeadSHA != candidate.HeadSHA ||
						intent.ProducingInvocationID != testProducingInvocationID ||
						intent.ReservationRunID != candidate.RunID {
						t.Errorf("settled execution intent = %+v under kind %q",
							intent, entry.Kind)
					}
					return nil
				}); err != nil {
					t.Fatalf("read settled execution intent: %v", err)
				}
				writesBeforeRetry := len(gh.writeRequests())
				if _, err := p.PublishExecution(
					t.Context(),
					publish.ExecutionCandidate{
						Candidate:             candidate,
						ProducingInvocationID: testProducingInvocationID,
					},
					testApprovedRecipes(),
				); err != nil {
					t.Fatalf("PublishExecution committed retry: %v", err)
				}
				if writes := gh.writeRequests(); len(writes) != writesBeforeRetry {
					t.Fatalf("committed retry duplicated a forge effect: %v", writes)
				}
				gh.mu.Lock()
				prs := append([]fakePR(nil), gh.prs...)
				gh.mu.Unlock()
				if len(prs) != 1 || !oneReviewedVerification(prs[0].Body) {
					t.Fatalf("committed retry duplicated or lost the Verification section: %#v", prs)
				}
				return
			}
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("PublishExecution error = %v, want %v", err, tt.wantErr)
			}
			assertDecisionRows(t, s, 1, 0)
			if requests := gh.requestLog(); len(requests) != 0 {
				t.Fatalf("refused execution publication reached forge: %v", requests)
			}
			key, err := reservation.Key()
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Read(t.Context(), func(tx *store.ReadTx) error {
				entry, err := tx.GetOutbox(t.Context(), key)
				if tt.source.omitReservation && errors.Is(err, store.ErrNotFound) {
					return nil
				}
				if err != nil {
					return err
				}
				if tt.source.omitReservation {
					t.Errorf("unreserved invocation unexpectedly holds kind %q", entry.Kind)
					return nil
				}
				if entry.Kind != publish.IntentKindReservation {
					t.Errorf("reservation kind = %q, want %q",
						entry.Kind, publish.IntentKindReservation)
				}
				return nil
			}); err != nil {
				t.Fatalf("read retained reservation: %v", err)
			}
		})
	}
}

const testMergeSHA = "2222222222222222222222222222222222222222"

func sealMovedHandoff(
	t *testing.T, s *store.Store, candidate *publish.Candidate, prove func(*domain.BaseRevision),
) {
	t.Helper()
	candidate.DispositionHistory = testDispositionHistory(t, s, *candidate)
	var cleanVerification domain.RequirementResolution
	for _, resolution := range testProductionResolutions(t, s, candidate.RunID) {
		if resolution.CheckClass == domain.CheckClassCleanVerification {
			cleanVerification = resolution
		}
	}
	check := domain.HandoffCheck{
		RunID: candidate.RunID, PublicationID: candidate.InvocationID,
		HeadSHA: candidate.HeadSHA, TipSHA: testOtherSHA,
	}
	if err := s.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		auth, err := tx.GetCandidateAuthorization(t.Context(), *candidate.AuthorizationID)
		if err != nil {
			return err
		}
		check.EvidenceBaseSHA = auth.BaseSHA
		if check.WorkflowAuditID, err = recordRunHandoffAudit(t, tx, candidate.RunID, check.TipSHA); err != nil {
			return err
		}
		if err := tx.SealHandoffTip(t.Context(), check, fixtureTime); err != nil {
			return err
		}
		if prove == nil {
			return nil
		}
		profile, err := tx.LatestTrustProfile(t.Context(), candidate.Repo)
		if err != nil {
			return err
		}
		tip := domain.BaseRevision{
			Repo: candidate.Repo, RepositoryID: profile.RepositoryID,
			BaseRef: candidate.BaseRef, BaseSHA: check.TipSHA,
		}
		prove(&tip)
		proof, err := domain.NewProspectiveMergeCheckProof(cleanVerification, domain.ProspectiveMergeIdentity{
			BaseSHA: check.TipSHA, HeadSHA: check.HeadSHA, MergeSHA: testMergeSHA,
		}, tip, *candidate.RecipeDigest)
		if err != nil {
			return err
		}
		if err := tx.RecordCheckProof(t.Context(), proof); err != nil {
			return err
		}
		check.Merge = &domain.HandoffMerge{MergeSHA: testMergeSHA, VerificationProofDigest: proof.Digest}
		return tx.ProveHandoffMerge(t.Context(), check.RunID, check.PublicationID, *check.Merge, fixtureTime)
	}); err != nil {
		t.Fatalf("seal moved handoff: %v", err)
	}
	candidate.BaseSHA = check.TipSHA
	candidate.HandoffCheck = &check
}

func TestPublishExecutionHandoffGate(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		prepare     func(t *testing.T, s *store.Store, candidate *publish.Candidate)
		rebind      func(t *testing.T, tx *store.InternalTx, candidate publish.Candidate) (int64, error)
		wantErr     error
		wantMessage string
	}{
		"advance after an unchanged seal": {
			prepare: func(t *testing.T, s *store.Store, candidate *publish.Candidate) {
				withTestHandoff(t, s, candidate)
			},
		},
		"moved tip with a verified merge": {
			prepare: func(t *testing.T, s *store.Store, candidate *publish.Candidate) {
				sealMovedHandoff(t, s, candidate, func(*domain.BaseRevision) {})
			},
		},
		"moved tip without a merge": {
			prepare: func(t *testing.T, s *store.Store, candidate *publish.Candidate) {
				sealMovedHandoff(t, s, candidate, nil)
			},
			wantErr: publish.ErrHandoffCheckUnsatisfied,
		},
		"merge proved for another repository": {
			prepare: func(t *testing.T, s *store.Store, candidate *publish.Candidate) {
				sealMovedHandoff(t, s, candidate, func(tip *domain.BaseRevision) {
					tip.Repo = "freeside-ai/other-repo"
				})
			},
			wantErr: publish.ErrHandoffCheckUnsatisfied,
		},
		"merge proved into another base ref": {
			prepare: func(t *testing.T, s *store.Store, candidate *publish.Candidate) {
				sealMovedHandoff(t, s, candidate, func(tip *domain.BaseRevision) {
					tip.BaseRef = "release"
				})
			},
			wantErr: publish.ErrHandoffCheckUnsatisfied,
		},
		"sealed over another evidence base": {
			prepare: func(t *testing.T, s *store.Store, candidate *publish.Candidate) {
				candidate.DispositionHistory = testDispositionHistory(t, s, *candidate)
				check := domain.HandoffCheck{
					RunID: candidate.RunID, PublicationID: candidate.InvocationID,
					HeadSHA: candidate.HeadSHA, EvidenceBaseSHA: testOtherSHA, TipSHA: testOtherSHA,
				}
				if err := s.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
					var err error
					if check.WorkflowAuditID, err = recordRunHandoffAudit(t, tx, candidate.RunID, check.TipSHA); err != nil {
						return err
					}
					return tx.SealHandoffTip(t.Context(), check, fixtureTime)
				}); err != nil {
					t.Fatal(err)
				}
				candidate.BaseSHA, candidate.HandoffCheck = check.TipSHA, &check
			},
			wantErr: publish.ErrHandoffCheckUnsatisfied,
		},
		"candidate names no check": {
			prepare: func(t *testing.T, s *store.Store, candidate *publish.Candidate) {
				withTestHandoff(t, s, candidate)
				candidate.HandoffCheck = nil
			},
			wantErr: publish.ErrHandoffCheckUnsatisfied,
		},
		"no sealed tip": {
			prepare: func(t *testing.T, s *store.Store, candidate *publish.Candidate) {
				candidate.DispositionHistory = testDispositionHistory(t, s, *candidate)
				candidate.BaseSHA = testBaseSHA
				candidate.HandoffCheck = &domain.HandoffCheck{
					RunID: candidate.RunID, PublicationID: candidate.InvocationID,
					HeadSHA: candidate.HeadSHA, EvidenceBaseSHA: testBaseSHA, TipSHA: testBaseSHA,
				}
			},
			wantErr: publish.ErrHandoffCheckUnsatisfied,
		},
		"check of another publication": {
			prepare: func(t *testing.T, s *store.Store, candidate *publish.Candidate) {
				own := candidate.InvocationID
				candidate.InvocationID = "inv-other"
				withTestHandoff(t, s, candidate)
				candidate.InvocationID = own
			},
			wantErr: publish.ErrHandoffCheckUnsatisfied,
		},
		"copy names another tip": {
			prepare: func(t *testing.T, s *store.Store, candidate *publish.Candidate) {
				withTestHandoff(t, s, candidate)
				forged := *candidate.HandoffCheck
				forged.TipSHA = testOtherSHA
				candidate.BaseSHA, candidate.HandoffCheck = testOtherSHA, &forged
			},
			wantErr: publish.ErrHandoffCheckUnsatisfied,
		},
		"base is not the sealed tip": {
			prepare: func(t *testing.T, s *store.Store, candidate *publish.Candidate) {
				withTestHandoff(t, s, candidate)
				candidate.BaseSHA = testOtherSHA
			},
			wantErr: publish.ErrHandoffCheckUnsatisfied,
		},
		"audit of another ref": {
			prepare: withTestHandoff,
			rebind: func(t *testing.T, tx *store.InternalTx, c publish.Candidate) (int64, error) {
				return recordTestHandoffAudit(t, tx, c.Repo, "release", c.BaseSHA)
			},
			wantErr:     publish.ErrHandoffCheckUnsatisfied,
			wantMessage: "cites workflow audit",
		},
		"audit of another commit": {
			prepare: withTestHandoff,
			rebind: func(t *testing.T, tx *store.InternalTx, c publish.Candidate) (int64, error) {
				return recordTestHandoffAudit(t, tx, c.Repo, c.BaseRef, testOtherSHA)
			},
			wantErr:     publish.ErrHandoffCheckUnsatisfied,
			wantMessage: "cites workflow audit",
		},
		"audit of another repository": {
			prepare: withTestHandoff,
			rebind: func(t *testing.T, tx *store.InternalTx, c publish.Candidate) (int64, error) {
				return recordTestHandoffAudit(t, tx, "freeside-ai/other-repo", c.BaseRef, c.BaseSHA)
			},
			wantErr:     publish.ErrHandoffCheckUnsatisfied,
			wantMessage: "cites workflow audit",
		},
		"moved tip from an audit of another ref": {
			prepare: func(t *testing.T, s *store.Store, candidate *publish.Candidate) {
				sealMovedHandoff(t, s, candidate, func(*domain.BaseRevision) {})
			},
			rebind: func(t *testing.T, tx *store.InternalTx, c publish.Candidate) (int64, error) {
				return recordTestHandoffAudit(t, tx, c.Repo, "release", c.BaseSHA)
			},
			wantErr:     publish.ErrHandoffCheckUnsatisfied,
			wantMessage: "cites workflow audit",
		},
		"no audit binding": {
			prepare: withTestHandoff,
			rebind: func(*testing.T, *store.InternalTx, publish.Candidate) (int64, error) {
				return 0, nil
			},
			wantErr:     publish.ErrHandoffCheckUnsatisfied,
			wantMessage: "names no workflow audit",
		},
		"unrecorded audit": {
			prepare: withTestHandoff,
			rebind: func(*testing.T, *store.InternalTx, publish.Candidate) (int64, error) {
				return 1 << 40, nil
			},
			wantErr:     publish.ErrHandoffCheckUnsatisfied,
			wantMessage: "which is not recorded",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			head := testHeadSHA
			path := filepath.Join(t.TempDir(), "store.db")
			s := newExecutionBoundStoreAt(t, path, executionChainOptions{exportHead: &head})
			seedDecisionRecords(t, s)
			reservation := seedExecutionPublicationChain(
				t, s, executionChainOptions{exportHead: &head},
			)
			audit := executionWorkflowAudit(t)
			audit.AuditedCommitSHA = "3333333333333333333333333333333333333333"
			gh := newFakeGitHub(t)
			p := storeBackedPublisher(t, s, gh, fixedWorkflowAuditor{audit: audit})
			candidate := testCandidate(t)
			candidate.RunID = reservation.RunID
			test.prepare(t, s, &candidate)
			if test.rebind != nil {
				rebindHandoffAudit(t, s, path, &candidate, test.rebind)
			}

			_, err := p.PublishExecution(t.Context(), publish.ExecutionCandidate{
				Candidate: candidate, ProducingInvocationID: testProducingInvocationID,
			}, testApprovedRecipes())
			if test.wantErr == nil {
				if err != nil {
					t.Fatalf("PublishExecution: %v", err)
				}
				return
			}
			if !errors.Is(err, test.wantErr) || !strings.Contains(err.Error(), test.wantMessage) {
				t.Fatalf("PublishExecution error = %v, want %v naming %q", err, test.wantErr, test.wantMessage)
			}
			assertDecisionRows(t, s, 1, 0)
			if requests := gh.requestLog(); len(requests) != 0 {
				t.Fatalf("refused handoff reached forge: %v", requests)
			}
			key, err := reservation.Key()
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Read(t.Context(), func(tx *store.ReadTx) error {
				entry, err := tx.GetOutbox(t.Context(), key)
				if err != nil {
					return err
				}
				if entry.Kind != publish.IntentKindReservation {
					t.Errorf("refused handoff changed reservation to %q", entry.Kind)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func rebindHandoffAudit(
	t *testing.T, s *store.Store, path string, candidate *publish.Candidate,
	rebind func(t *testing.T, tx *store.InternalTx, candidate publish.Candidate) (int64, error),
) {
	t.Helper()
	var auditID int64
	if err := s.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		var err error
		auditID, err = rebind(t, tx, *candidate)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var column any
	if auditID != 0 {
		column = auditID
	}
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	result, updateErr := raw.ExecContext(t.Context(),
		`UPDATE publication_handoff_checks SET workflow_audit_id = ? WHERE run_id = ? AND publication_id = ?`,
		column, candidate.RunID, candidate.InvocationID)
	closeErr := raw.Close()
	if updateErr != nil || closeErr != nil {
		t.Fatal(errors.Join(updateErr, closeErr))
	}
	if updated, err := result.RowsAffected(); err != nil || updated != 1 {
		t.Fatalf("handoff checks rebound = %d, %v, want 1", updated, err)
	}
	rebound := *candidate.HandoffCheck
	rebound.WorkflowAuditID = auditID
	candidate.HandoffCheck = &rebound
}

func TestPublishExecutionRejectsDispositionHistoryFromAnotherStore(t *testing.T) {
	t.Parallel()
	head := testHeadSHA
	s := newExecutionBoundStore(t, executionChainOptions{exportHead: &head})
	seedDecisionRecords(t, s)
	reservation := seedExecutionPublicationChain(
		t, s, executionChainOptions{exportHead: &head},
	)
	gh := newFakeGitHub(t)
	p := storeBackedPublisher(
		t, s, gh, fixedWorkflowAuditor{audit: executionWorkflowAudit(t)},
	)
	candidate := testCandidate(t)
	candidate.RunID = reservation.RunID
	foreign := newExecutionBoundStore(t, executionChainOptions{})
	seedDecisionRecords(t, foreign)
	candidate.DispositionHistory = testDispositionHistory(t, foreign, candidate)

	_, err := p.PublishExecution(t.Context(), publish.ExecutionCandidate{
		Candidate: candidate, ProducingInvocationID: testProducingInvocationID,
	}, testApprovedRecipes())
	if err == nil || !strings.Contains(err.Error(), "does not come from the publisher decision store") {
		t.Fatalf("PublishExecution foreign disposition store = %v", err)
	}
	assertDecisionRows(t, s, 0, 0)
	if requests := gh.requestLog(); len(requests) != 0 {
		t.Fatalf("foreign disposition store reached forge: %v", requests)
	}
}

func TestPublishExecutionReauthenticatesDispositionHistoryInDecisionTransaction(t *testing.T) {
	t.Parallel()
	head := testHeadSHA
	s := newExecutionBoundStore(t, executionChainOptions{exportHead: &head})
	seedDecisionRecords(t, s)
	reservation := seedExecutionPublicationChain(
		t, s, executionChainOptions{exportHead: &head},
	)
	gh := newFakeGitHub(t)
	p := storeBackedPublisher(
		t, s, gh, fixedWorkflowAuditor{audit: executionWorkflowAudit(t)},
	)
	candidate := testCandidate(t)
	candidate.RunID = reservation.RunID
	withTestHandoff(t, s, &candidate)
	failure := domain.ReviewFailure{
		InvocationID: "review-failure-after-snapshot", RunID: candidate.RunID, Round: 2,
		BaseSHA: testOtherSHA, HeadSHA: candidate.HeadSHA,
		Class: domain.ReviewFailureContradiction, Reason: "late authoritative failure",
		ObservedAt: fixtureTime.Add(time.Minute),
	}
	if err := s.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.PutReviewFailure(t.Context(), failure)
	}); err != nil {
		t.Fatal(err)
	}
	_, err := p.PublishExecution(t.Context(), publish.ExecutionCandidate{
		Candidate: candidate, ProducingInvocationID: testProducingInvocationID,
	}, testApprovedRecipes())
	if err == nil || !strings.Contains(err.Error(), "latest review failure supersedes clean review") {
		t.Fatalf("PublishExecution after late review failure = %v", err)
	}
	assertDecisionRows(t, s, 1, 0)
	if requests := gh.requestLog(); len(requests) != 0 {
		t.Fatalf("late review failure reached forge: %v", requests)
	}
}

func TestPublishExecutionRejectsForeignReviewInstructionsAtDecision(t *testing.T) {
	t.Parallel()
	head := testHeadSHA
	s := newExecutionBoundStore(t, executionChainOptions{exportHead: &head})
	seedDecisionRecords(t, s)
	reservation := seedExecutionPublicationChain(
		t, s, executionChainOptions{exportHead: &head},
	)
	gh := newFakeGitHub(t)
	p := storeBackedPublisher(
		t, s, gh, fixedWorkflowAuditor{audit: executionWorkflowAudit(t)},
	)
	candidate := testCandidate(t)
	candidate.RunID = reservation.RunID
	withTestHandoff(t, s, &candidate)
	foreign, err := domain.NewReviewRecord(domain.ReviewRecord{
		InvocationID: "review-foreign-instructions", RunID: candidate.RunID, Round: 2,
		Admission:           fake.RecordAdmission(domain.RoleReviewer, candidate.RunID, "review-foreign-instructions"),
		ConfigurationDigest: testRecipe,
		InstructionDigest:   domain.Digest("sha256:" + strings.Repeat("9", 64)),
		BaseSHA:             testOtherSHA, HeadSHA: candidate.HeadSHA,
		CompletedAt:        fixtureTime.Add(time.Minute),
		CompletionEvidence: domain.Digest("sha256:" + strings.Repeat("8", 64)),
		Outcome:            domain.ReviewClean,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.PutReviewRecord(t.Context(), foreign, nil)
	}); err != nil {
		t.Fatal(err)
	}
	_, err = p.PublishExecution(t.Context(), publish.ExecutionCandidate{
		Candidate: candidate, ProducingInvocationID: testProducingInvocationID,
	}, testApprovedRecipes())
	if err == nil || !strings.Contains(err.Error(), "review authority disagrees") {
		t.Fatalf("PublishExecution under foreign review instructions = %v", err)
	}
	assertDecisionRows(t, s, 1, 0)
	if requests := gh.requestLog(); len(requests) != 0 {
		t.Fatalf("foreign review instructions reached forge: %v", requests)
	}
}

func TestPublishExecutionReportsReviewConfigurationMismatchAtDecision(t *testing.T) {
	t.Parallel()
	head := testHeadSHA
	s := newExecutionBoundStore(t, executionChainOptions{exportHead: &head})
	seedDecisionRecords(t, s)
	reservation := seedExecutionPublicationChain(
		t, s, executionChainOptions{exportHead: &head},
	)
	gh := newFakeGitHub(t)
	p := storeBackedPublisher(
		t, s, gh, fixedWorkflowAuditor{audit: executionWorkflowAudit(t)},
	)
	candidate := testCandidate(t)
	candidate.RunID = reservation.RunID
	withTestHandoff(t, s, &candidate)
	drifted := domain.Digest("sha256:" + strings.Repeat("7", 64))
	record, err := domain.NewReviewRecord(domain.ReviewRecord{
		InvocationID: "review-drifted-configuration", RunID: candidate.RunID, Round: 2,
		Admission:           fake.RecordAdmission(domain.RoleReviewer, candidate.RunID, "review-drifted-configuration"),
		ConfigurationDigest: drifted,
		InstructionDigest:   domain.Digest("sha256:" + strings.Repeat("d", 64)),
		BaseSHA:             testBaseSHA, HeadSHA: candidate.HeadSHA,
		CompletedAt:        fixtureTime.Add(time.Minute),
		CompletionEvidence: domain.Digest("sha256:" + strings.Repeat("8", 64)),
		Outcome:            domain.ReviewClean,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.PutReviewRecord(t.Context(), record, nil)
	}); err != nil {
		t.Fatal(err)
	}
	_, err = p.PublishExecution(t.Context(), publish.ExecutionCandidate{
		Candidate: candidate, ProducingInvocationID: testProducingInvocationID,
	}, testApprovedRecipes())
	if !errors.Is(err, domain.ErrReviewConfigurationUnapproved) ||
		!strings.Contains(err.Error(), string(testRecipe)) ||
		!strings.Contains(err.Error(), string(drifted)) {
		t.Fatalf("PublishExecution under drifted review configuration = %v", err)
	}
	assertDecisionRows(t, s, 1, 0)
	if requests := gh.requestLog(); len(requests) != 0 {
		t.Fatalf("drifted review configuration reached forge: %v", requests)
	}
}

func TestPublishExecutionRecoversCommittedIntentAfterTargetAdvances(t *testing.T) {
	t.Parallel()
	head := testHeadSHA
	s := newExecutionBoundStore(t, executionChainOptions{exportHead: &head})
	seedDecisionRecords(t, s)
	reservation := seedExecutionPublicationChain(
		t, s, executionChainOptions{exportHead: &head},
	)
	audit := executionWorkflowAudit(t)
	auditor := &fixedWorkflowAuditor{audit: audit}
	gh := newFakeGitHub(t)
	p := storeBackedPublisher(t, s, gh, auditor)
	candidate := testCandidate(t)
	candidate.RunID = reservation.RunID
	withTestHandoff(t, s, &candidate)
	execution := publish.ExecutionCandidate{
		Candidate: candidate, ProducingInvocationID: testProducingInvocationID,
	}
	interrupt := errors.New("interrupt after intent")
	if _, err := p.PublishExecutionAfterGateAndFinalize(
		t.Context(), execution, testApprovedRecipes(),
		func(context.Context, publish.GatedHead) error { return interrupt },
	); !errors.Is(err, interrupt) {
		t.Fatalf("first publication = %v, want interruption", err)
	}
	assertDecisionRows(t, s, 1, 1)
	key, err := publish.IntentKey(candidate.InvocationID, publish.IntentKindPublication)
	if err != nil {
		t.Fatal(err)
	}
	var entry store.QueueEntry
	if err := s.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		entry, err = tx.GetOutbox(t.Context(), key)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	intent, err := publish.DecodeIntent(entry.Payload)
	if err != nil {
		t.Fatal(err)
	}
	if intent.DispositionHistoryDigest == "" {
		t.Fatal("committed execution intent did not freeze the disposition history digest")
	}

	auditor.audit.AuditedCommitSHA = testOtherSHA
	result, err := p.PublishExecutionAfterGateAndFinalize(
		t.Context(), execution, testApprovedRecipes(),
		func(_ context.Context, gated publish.GatedHead) error {
			gh.mu.Lock()
			gh.refs[gated.Identity().BranchName()] = gated.SourceHeadSHA()
			gh.mu.Unlock()
			return nil
		},
	)
	if err != nil {
		t.Fatalf("committed-intent recovery after target advance: %v", err)
	}
	if !result.PRCreated || result.PRNumber == 0 {
		t.Fatalf("recovery result = %+v, want created PR", result)
	}
}

func TestPublishExecutionRevalidatesReadinessProofsOnCommittedRetry(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "store.db")
	head := testHeadSHA
	s := newExecutionBoundStoreAt(t, path, executionChainOptions{exportHead: &head})
	seedDecisionRecords(t, s)
	reservation := seedExecutionPublicationChain(
		t, s, executionChainOptions{exportHead: &head},
	)
	gh := newFakeGitHub(t)
	p := storeBackedPublisher(
		t, s, gh, fixedWorkflowAuditor{audit: executionWorkflowAudit(t)},
	)
	candidate := testCandidate(t)
	candidate.RunID = reservation.RunID
	withTestHandoff(t, s, &candidate)
	execution := publish.ExecutionCandidate{
		Candidate: candidate, ProducingInvocationID: testProducingInvocationID,
	}
	interrupt := errors.New("interrupt after intent")
	if _, err := p.PublishExecutionAfterGateAndFinalize(
		t.Context(), execution, testApprovedRecipes(),
		func(context.Context, publish.GatedHead) error { return interrupt },
	); !errors.Is(err, interrupt) {
		t.Fatalf("first publication = %v, want interruption", err)
	}
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	result, deleteErr := raw.ExecContext(
		t.Context(),
		"DELETE FROM check_proofs WHERE rowid = (SELECT MIN(rowid) FROM check_proofs)",
	)
	closeErr := raw.Close()
	if deleteErr != nil || closeErr != nil {
		t.Fatal(errors.Join(deleteErr, closeErr))
	}
	if deleted, err := result.RowsAffected(); err != nil || deleted != 1 {
		t.Fatalf("readiness proof rows deleted = %d, %v, want 1", deleted, err)
	}
	callbackCalled := false
	if _, err := p.PublishExecutionAfterGateAndFinalize(
		t.Context(), execution, testApprovedRecipes(),
		func(context.Context, publish.GatedHead) error {
			callbackCalled = true
			return nil
		},
	); err == nil || !strings.Contains(err.Error(), "validate persisted readiness derivation") {
		t.Fatalf("committed retry after proof loss = %v", err)
	}
	if callbackCalled {
		t.Fatal("committed retry reached external effect after proof loss")
	}
	if requests := gh.requestLog(); len(requests) != 0 {
		t.Fatalf("committed retry after proof loss reached forge: %v", requests)
	}
}

func TestPublishExecutionRejectsIntentFormatMismatch(t *testing.T) {
	t.Parallel()
	testPublishExecutionRejectsModernIntentMutation(
		t,
		`UPDATE outbox SET payload_version = 4 WHERE idempotency_key = ?`,
		"disagrees with outbox format",
	)
}

func TestPublishExecutionRejectsModernIntentHistoryRemoval(t *testing.T) {
	t.Parallel()
	testPublishExecutionRejectsModernIntentMutation(
		t,
		`UPDATE outbox
		 SET payload = CAST(json_remove(payload, '$.disposition_history_digest') AS BLOB)
		 WHERE idempotency_key = ?`,
		"already committed a different intent",
	)
}

func TestValidateIntentDispositionHistoryRejectsCurrentFormatWithoutDigest(t *testing.T) {
	t.Parallel()
	head := testHeadSHA
	s := newExecutionBoundStore(t, executionChainOptions{exportHead: &head})
	seedDecisionRecords(t, s)
	reservation := seedExecutionPublicationChain(
		t, s, executionChainOptions{exportHead: &head},
	)
	candidate := testCandidate(t)
	candidate.RunID = reservation.RunID
	withTestHandoff(t, s, &candidate)
	intent := publish.Intent{FormatVersion: publish.IntentFormatCurrent}
	if err := publish.ValidateIntentDispositionHistory(intent, candidate); !errors.Is(err, publish.ErrPublicationConflict) {
		t.Fatalf("current intent without disposition digest = %v, want ErrPublicationConflict", err)
	}
}

func testPublishExecutionRejectsModernIntentMutation(t *testing.T, mutation, want string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "store.db")
	head := testHeadSHA
	s := newExecutionBoundStoreAt(t, path, executionChainOptions{exportHead: &head})
	seedDecisionRecords(t, s)
	reservation := seedExecutionPublicationChain(
		t, s, executionChainOptions{exportHead: &head},
	)
	gh := newFakeGitHub(t)
	p := storeBackedPublisher(
		t, s, gh, fixedWorkflowAuditor{audit: executionWorkflowAudit(t)},
	)
	candidate := testCandidate(t)
	candidate.RunID = reservation.RunID
	withTestHandoff(t, s, &candidate)
	execution := publish.ExecutionCandidate{
		Candidate: candidate, ProducingInvocationID: testProducingInvocationID,
	}
	interrupt := errors.New("interrupt after intent")
	if _, err := p.PublishExecutionAfterGateAndFinalize(
		t.Context(), execution, testApprovedRecipes(),
		func(context.Context, publish.GatedHead) error { return interrupt },
	); !errors.Is(err, interrupt) {
		t.Fatalf("first publication = %v, want interruption", err)
	}
	key, err := publish.IntentKey(candidate.InvocationID, publish.IntentKindPublication)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	downgradeResult, downgradeErr := raw.ExecContext(
		t.Context(),
		mutation,
		key,
	)
	if downgradeErr != nil {
		_ = raw.Close()
		t.Fatal(downgradeErr)
	}
	if updated, err := downgradeResult.RowsAffected(); err != nil || updated != 1 {
		_ = raw.Close()
		t.Fatalf("publication intents downgraded = %d, %v, want 1", updated, err)
	}
	var downgradedPayload []byte
	if err := raw.QueryRowContext(
		t.Context(), "SELECT payload FROM outbox WHERE idempotency_key = ?", key,
	).Scan(&downgradedPayload); err != nil {
		_ = raw.Close()
		t.Fatal(err)
	}
	_, digestErr := raw.ExecContext(
		t.Context(), "UPDATE outbox SET payload_digest = ? WHERE idempotency_key = ?",
		contentaddr.Sum(downgradedPayload), key,
	)
	closeErr := raw.Close()
	if digestErr != nil || closeErr != nil {
		t.Fatal(errors.Join(digestErr, closeErr))
	}
	callbackCalled := false
	if _, err := p.PublishExecutionAfterGateAndFinalize(
		t.Context(), execution, testApprovedRecipes(),
		func(context.Context, publish.GatedHead) error {
			callbackCalled = true
			return nil
		},
	); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("mutated modern retry error = %v, want %q", err, want)
	}
	if callbackCalled {
		t.Fatal("mutated modern retry reached external callback")
	}
	if requests := gh.requestLog(); len(requests) != 0 {
		t.Fatalf("mutated modern retry reached forge: %v", requests)
	}
}

func TestPublishExecutionAuthenticatesFrozenAdmissionAndExport(t *testing.T) {
	t.Parallel()
	storePath := filepath.Join(t.TempDir(), "store.db")
	initial := storetest.Open(t, storePath, executionStoreOptions())
	seedDecisionRecords(t, initial)
	head := testHeadSHA
	reservation := seedExecutionPublicationChain(
		t, initial, executionChainOptions{exportHead: &head},
	)
	if err := initial.Close(); err != nil {
		t.Fatalf("close initial store: %v", err)
	}

	currentOptions := executionStoreOptions()
	currentOptions.AdmissionFloors[domain.ModeUnattended] = domain.NewCapabilitySnapshot(domain.CapWorkspaceSnapshot)
	current := storetest.Open(t, storePath, currentOptions)
	if err := current.Read(t.Context(), func(tx *store.ReadTx) error {
		_, err := tx.GetExecutionAdmission(t.Context(), testProducingInvocationID)
		return err
	}); !errors.Is(err, domain.ErrCapabilityBelowFloor) {
		t.Fatalf("current admission read = %v, want raised-floor refusal", err)
	}

	gh := newFakeGitHub(t)
	p := storeBackedPublisher(
		t, current, gh, fixedWorkflowAuditor{audit: executionWorkflowAudit(t)},
	)
	candidate := testCandidate(t)
	candidate.RunID = reservation.RunID
	withTestHandoff(t, current, &candidate)
	if _, err := p.PublishExecution(
		t.Context(),
		publish.ExecutionCandidate{
			Candidate:             candidate,
			ProducingInvocationID: testProducingInvocationID,
		},
		testApprovedRecipes(),
	); err != nil {
		t.Fatalf("PublishExecution under raised current floor: %v", err)
	}
	assertDecisionRows(t, current, 1, 1)
}

func TestStorePublicationDecisionCommitsAuditWhenTheInvocationIsReserved(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedDecisionRecords(t, s)
	candidate := testCandidate(t)
	other, err := publish.NewReservation(candidate.InvocationID, "run-other")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		return publish.ClaimInvocation(t.Context(), tx, other)
	}); err != nil {
		t.Fatalf("ClaimInvocation: %v", err)
	}
	gh := newFakeGitHub(t)
	p := storeBackedPublisher(t, s, gh, fixedWorkflowAuditor{audit: testWorkflowAudit(t)})

	if _, err := p.Publish(t.Context(), candidate, testApprovedRecipes()); !errors.Is(err, publish.ErrInvocationReserved) {
		t.Fatalf("Publish error = %v, want ErrInvocationReserved", err)
	}
	assertDecisionRows(t, s, 1, 0)
	if writes := gh.writeRequests(); len(writes) != 0 {
		t.Fatalf("reserved invocation reached forge writes: %v", writes)
	}
}

func TestStorePublicationDecisionRecordsNothingWhenTheFreshAuditFails(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	seedDecisionRecords(t, s)
	auditErr := errors.New("github audit unavailable")
	gh := newFakeGitHub(t)
	p := storeBackedPublisher(t, s, gh, fixedWorkflowAuditor{err: auditErr})

	if _, err := p.Publish(t.Context(), testCandidate(t), testApprovedRecipes()); !errors.Is(err, auditErr) {
		t.Fatalf("Publish error = %v, want %v", err, auditErr)
	}
	assertDecisionRows(t, s, 0, 0)
	if writes := gh.writeRequests(); len(writes) != 0 {
		t.Fatalf("failed audit reached forge writes: %v", writes)
	}
}

func TestPublishExecutionRefusesAScopeDecisionTheStoreDidNotRecord(t *testing.T) {
	t.Parallel()
	head := testHeadSHA
	s := newExecutionBoundStore(t, executionChainOptions{exportHead: &head})
	seedDecisionRecords(t, s)
	reservation := seedExecutionPublicationChain(
		t, s, executionChainOptions{exportHead: &head},
	)
	gh := newFakeGitHub(t)
	p := storeBackedPublisher(
		t, s, gh, fixedWorkflowAuditor{audit: executionWorkflowAudit(t)},
	)
	candidate := testCandidate(t)
	candidate.RunID = reservation.RunID
	candidate.ScopeDecision = &domain.ScopeDecisionFacts{
		Paths:         []string{"outside/file.go"},
		DeclaredPaths: []string{"inside/"},
		HeadSHA:       candidate.HeadSHA,
		CommandID:     "command-forged",
		Answer:        "proceed",
		DecidedAt:     time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	}
	candidate.DispositionHistory = testDispositionHistory(t, s, candidate)

	_, err := p.PublishExecution(t.Context(), publish.ExecutionCandidate{
		Candidate: candidate, ProducingInvocationID: testProducingInvocationID,
	}, testApprovedRecipes())
	if !errors.Is(err, publish.ErrUnauthorizedPublication) || !strings.Contains(err.Error(), "scope decision differs from durable command") {
		t.Fatalf("PublishExecution with an unrecorded scope decision = %v", err)
	}
	assertDecisionRows(t, s, 0, 0)
	if requests := gh.requestLog(); len(requests) != 0 {
		t.Fatalf("unrecorded scope decision reached forge: %v", requests)
	}
}

func TestPublishSuccessorRefusesASuccessorTheStoreDidNotRecord(t *testing.T) {
	t.Parallel()
	head := testHeadSHA
	s := newExecutionBoundStore(t, executionChainOptions{exportHead: &head})
	seedDecisionRecords(t, s)
	reservation := seedExecutionPublicationChain(
		t, s, executionChainOptions{exportHead: &head},
	)
	gh := newFakeGitHub(t)
	p := storeBackedPublisher(
		t, s, gh, fixedWorkflowAuditor{audit: executionWorkflowAudit(t)},
	)
	candidate := testCandidate(t)
	candidate.RunID = reservation.RunID
	candidate.Branch = "freeside/forged-successor"
	candidate.DispositionHistory = testDispositionHistory(t, s, candidate)
	candidate.Successor = &publicationrecord.SuccessorTarget{
		ItemID:   "item-forged",
		Identity: domain.Digest("sha256:" + strings.Repeat("d", 64)),
		HeadSHA:  testOtherSHA,
		PRNumber: 7,
		Branch:   candidate.Branch,
	}

	updated := false
	_, err := p.PublishSuccessorAfterGateAndFinalize(t.Context(), publish.ExecutionCandidate{
		Candidate: candidate, ProducingInvocationID: testProducingInvocationID,
	}, testApprovedRecipes(), func(context.Context, publish.GatedUpdate) error {
		updated = true
		return nil
	})
	if !errors.Is(err, publish.ErrUnauthorizedPublication) || updated {
		t.Fatalf("PublishSuccessorAfterGateAndFinalize with an unrecorded successor = %v", err)
	}
	assertDecisionRows(t, s, 0, 0)
	if requests := gh.requestLog(); len(requests) != 0 {
		t.Fatalf("unrecorded successor reached forge: %v", requests)
	}
}

func TestPublishExecutionRefusesAFirstPublicationAHandoffConflictReplaced(t *testing.T) {
	t.Parallel()
	head := testHeadSHA
	s := newExecutionBoundStoreAt(t, filepath.Join(t.TempDir(), "store.db"), executionChainOptions{exportHead: &head})
	seedDecisionRecords(t, s)
	reservation := seedExecutionPublicationChain(t, s, executionChainOptions{exportHead: &head, productionID: true})
	gh := newFakeGitHub(t)
	p := storeBackedPublisher(t, s, gh, fixedWorkflowAuditor{audit: executionWorkflowAudit(t)})
	candidate := testCandidate(t)
	candidate.RunID = reservation.RunID
	candidate.InvocationID = domain.ProductionPublicationInvocationID(candidate.RunID)
	sealMovedHandoff(t, s, &candidate, nil)
	check := candidate.HandoffCheck
	successor := domain.PublicationSuccessor{
		Version: domain.PublicationHandoffConflictVersion, Origin: domain.PublicationSuccessorHandoffConflict,
		RunID: candidate.RunID, PredecessorItemID: domain.ProductionReadyItemID(candidate.RunID),
		PriorReviewInvocationID: "review-" + domain.InvocationID(candidate.RunID), ReviewRound: 2,
		Reentry:              &domain.PublicationSuccessorReentry{BaseSHA: check.TipSHA, HeadSHA: check.HeadSHA},
		HandoffConflictCause: domain.HandoffConflictTextual, FirstPublication: true,
	}
	if err := s.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.RecordPublicationSuccessor(t.Context(), successor)
	}); err != nil {
		t.Fatalf("record handoff conflict successor: %v", err)
	}
	_, err := p.PublishExecution(t.Context(), publish.ExecutionCandidate{
		Candidate: candidate, ProducingInvocationID: testProducingInvocationID,
	}, testApprovedRecipes())
	if !errors.Is(err, publish.ErrUnauthorizedPublication) || !strings.Contains(err.Error(), "was replaced by") {
		t.Fatalf("PublishExecution error = %v, want the replaced first publication refused", err)
	}
	if requests := gh.requestLog(); len(requests) != 0 {
		t.Fatalf("replaced publication reached forge: %v", requests)
	}
	key, err := reservation.Key()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Read(t.Context(), func(tx *store.ReadTx) error {
		entry, err := tx.GetOutbox(t.Context(), key)
		if err != nil {
			return err
		}
		if entry.Kind != publish.IntentKindReservation {
			t.Errorf("replaced publication committed a %q intent", entry.Kind)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPublishExecutionHandoffGateRefusesAMergeProofOfAnotherVerification(t *testing.T) {
	t.Parallel()
	otherRecipe := domain.Digest("sha256:" + strings.Repeat("9", 64))
	for name, alter := range map[string]func(resolution *domain.RequirementResolution, recipe *domain.Digest, others []domain.RequirementResolution){
		"another recipe": func(_ *domain.RequirementResolution, recipe *domain.Digest, _ []domain.RequirementResolution) {
			*recipe = otherRecipe
		},
		"another resolution": func(resolution *domain.RequirementResolution, _ *domain.Digest, _ []domain.RequirementResolution) {
			other, err := domain.NewRequirementResolution(domain.RequirementResolutionInput{
				RequirementKey: resolution.RequirementKey, CheckClass: resolution.CheckClass,
				Kind: resolution.Kind, Applicable: resolution.Applicable,
				BaseDependent: resolution.BaseDependent, RequirementSetDigest: resolution.RequirementSetDigest,
				FloorRegistryGeneration: resolution.FloorRegistryGeneration, ResolvedPolicyDigest: otherRecipe,
			})
			if err != nil {
				panic(err)
			}
			*resolution = other
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			head := testHeadSHA
			options := executionStoreOptions()
			options.ApprovedRecipes[otherRecipe] = true
			s := storetest.Open(t, filepath.Join(t.TempDir(), "store.db"), options)
			seedDecisionRecords(t, s)
			reservation := seedExecutionPublicationChain(t, s, executionChainOptions{exportHead: &head})
			audit := executionWorkflowAudit(t)
			gh := newFakeGitHub(t)
			p := storeBackedPublisher(t, s, gh, fixedWorkflowAuditor{audit: audit})
			candidate := testCandidate(t)
			candidate.RunID = reservation.RunID
			candidate.DispositionHistory = testDispositionHistory(t, s, candidate)
			resolutions := testProductionResolutions(t, s, candidate.RunID)
			var resolution domain.RequirementResolution
			for _, r := range resolutions {
				if r.CheckClass == domain.CheckClassCleanVerification {
					resolution = r
				}
			}
			recipe := *candidate.RecipeDigest
			alter(&resolution, &recipe, resolutions)
			check := domain.HandoffCheck{
				RunID: candidate.RunID, PublicationID: candidate.InvocationID,
				HeadSHA: candidate.HeadSHA, TipSHA: testOtherSHA,
			}
			if err := s.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
				auth, err := tx.GetCandidateAuthorization(t.Context(), *candidate.AuthorizationID)
				if err != nil {
					return err
				}
				check.EvidenceBaseSHA = auth.BaseSHA
				if check.WorkflowAuditID, err = recordRunHandoffAudit(t, tx, candidate.RunID, check.TipSHA); err != nil {
					return err
				}
				if err := tx.SealHandoffTip(t.Context(), check, fixtureTime); err != nil {
					return err
				}
				profile, err := tx.LatestTrustProfile(t.Context(), candidate.Repo)
				if err != nil {
					return err
				}
				if err := tx.RecordRequirementResolution(t.Context(), resolution); err != nil {
					return err
				}
				proof, err := domain.NewProspectiveMergeCheckProof(resolution, domain.ProspectiveMergeIdentity{
					BaseSHA: check.TipSHA, HeadSHA: check.HeadSHA, MergeSHA: testMergeSHA,
				}, domain.BaseRevision{
					Repo: candidate.Repo, RepositoryID: profile.RepositoryID,
					BaseRef: candidate.BaseRef, BaseSHA: check.TipSHA,
				}, recipe)
				if err != nil {
					return err
				}
				if err := tx.RecordCheckProof(t.Context(), proof); err != nil {
					return err
				}
				check.Merge = &domain.HandoffMerge{MergeSHA: testMergeSHA, VerificationProofDigest: proof.Digest}
				return tx.ProveHandoffMerge(t.Context(), check.RunID, check.PublicationID, *check.Merge, fixtureTime)
			}); err != nil {
				t.Fatalf("seal moved handoff: %v", err)
			}
			candidate.BaseSHA = check.TipSHA
			candidate.HandoffCheck = &check
			_, err := p.PublishExecution(t.Context(), publish.ExecutionCandidate{
				Candidate: candidate, ProducingInvocationID: testProducingInvocationID,
			}, testApprovedRecipes())
			if !errors.Is(err, publish.ErrHandoffCheckUnsatisfied) {
				t.Fatalf("PublishExecution error = %v, want ErrHandoffCheckUnsatisfied", err)
			}
			if requests := gh.requestLog(); len(requests) != 0 {
				t.Fatalf("refused handoff reached forge: %v", requests)
			}
		})
	}
}

func TestConvergeOutcomeRefusesAnExecutionRepairFromAnotherRun(t *testing.T) {
	t.Parallel()
	matchingHead := testHeadSHA
	source := executionChainOptions{exportHead: &matchingHead}
	s := newExecutionBoundStore(t, source)
	seedDecisionRecords(t, s)
	reservation := seedExecutionPublicationChain(t, s, source)
	gh := newFakeGitHub(t)
	p := storeBackedPublisher(t, s, gh, fixedWorkflowAuditor{audit: executionWorkflowAudit(t)})
	candidate := testCandidate(t)
	candidate.RunID = reservation.RunID
	withTestHandoff(t, s, &candidate)
	result, err := p.PublishExecution(t.Context(), publish.ExecutionCandidate{
		Candidate: candidate, ProducingInvocationID: testProducingInvocationID,
	}, testApprovedRecipes())
	if err != nil {
		t.Fatalf("PublishExecution: %v", err)
	}
	outcome := fixtureOutcome()
	outcome.Branch, outcome.PRNumber = result.Branch, result.PRNumber
	if err := p.ConvergeOutcome(t.Context(), candidate, testApprovedRecipes(), result.Identity, outcome); err != nil {
		t.Fatalf("ConvergeOutcome of the publishing run: %v", err)
	}
	moved := testCandidate(t)
	moved.RunID = "run-other"
	withTestHandoff(t, s, &moved)
	gh.prs[0].Body = result.Identity.Marker()
	writes := len(gh.writeRequests())
	err = p.ConvergeOutcome(t.Context(), moved, testApprovedRecipes(), result.Identity, outcome)
	if !errors.Is(err, publish.ErrPublicationConflict) {
		t.Fatalf("repair from another run error = %v, want publication conflict", err)
	}
	if after := gh.writeRequests(); len(after) != writes {
		t.Fatalf("repair from another run wrote to the forge: %v", after[writes:])
	}
	if err := p.ConvergeOutcome(t.Context(), candidate, testApprovedRecipes(), result.Identity, outcome); err != nil {
		t.Fatalf("repair by the publishing run: %v", err)
	}
	if after := gh.writeRequests(); len(after) != writes+1 {
		t.Fatalf("repair by the publishing run writes = %v, want one", after[writes:])
	}
}
