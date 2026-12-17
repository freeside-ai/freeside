package store_test

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

const supersedeConfigDigest = domain.Digest("sha256:2222222222222222222222222222222222222222222222222222222222222222")

type supersedeFixture struct {
	store *store.Store
	path  string
	stale domain.ExecutionAdmission
	fresh domain.ExecutionAdmission
}

func unattendedSupersedeOptions() store.Options {
	return store.Options{
		AdmissionFloors: map[domain.OperatingMode]domain.CapabilitySnapshot{
			domain.ModeAttendedDev: domain.NewCapabilitySnapshot(domain.CapPostExitExport),
			domain.ModeUnattended:  domain.NewCapabilitySnapshot(domain.CapPostExitExport),
		},
		ApprovedCredentialModes: []domain.CredentialMode{domain.CredentialSubscriptionContained},
		BackupHealthSource:      healthyBackupHealthSource(),
	}
}

func seedConformanceFor(t *testing.T, s *store.Store, digest domain.Digest) {
	t.Helper()
	seedConformanceOn(t, s, domain.DaemonHostID, digest)
}

func seedConformanceOn(t *testing.T, s *store.Store, host domain.ExecutionHostID, digest domain.Digest) {
	t.Helper()
	record, err := domain.NewBackendConformance(domain.BackendConformanceInput{
		Backend: domain.BackendFreshVMReadOnlyVolumeHandoff, Outcome: domain.ConformancePassed,
		ConfigurationDigest: digest, Capabilities: conformantCapabilities(t), ProvedAt: admissionEpoch,
	})
	if err != nil {
		t.Fatalf("NewBackendConformance: %v", err)
	}
	if err := s.WriteInternal(context.Background(), func(tx *store.InternalTx) error {
		_, err := tx.RecordBackendConformance(context.Background(), host, record)
		return err
	}); err != nil {
		t.Fatalf("seed conformance for %s: %v", digest, err)
	}
}

func seedHostConformance(t *testing.T, s *store.Store, host domain.ExecutionHostID, digest domain.Digest) {
	t.Helper()
	if err := s.Write(context.Background(), func(tx *store.WriteTx) error {
		err := tx.AddExecutionHost(context.Background(), extraExecutionHost(host, string(host)))
		if errors.Is(err, domain.ErrExecutionHostExists) {
			return nil
		}
		return err
	}); err != nil {
		t.Fatalf("add host %s: %v", host, err)
	}
	record, err := domain.NewBackendConformance(domain.BackendConformanceInput{
		Backend: domain.BackendFreshVMReadOnlyVolumeHandoff, Outcome: domain.ConformancePassed,
		ConfigurationDigest: digest, Capabilities: conformantCapabilities(t), ProvedAt: admissionEpoch,
	})
	if err != nil {
		t.Fatalf("NewBackendConformance: %v", err)
	}
	recordConformanceOn(t, s, host, record)
}

func newSupersedeFixture(
	t *testing.T, staleMutate, freshMutate func(*domain.ExecutionAdmissionInput), freshConformant bool,
) supersedeFixture {
	t.Helper()
	profile := testTrustProfile(t, "owner/repo", 424242)
	unattended := func(in *domain.ExecutionAdmissionInput) {
		in.OperatingMode = domain.ModeUnattended
		in.Capabilities = conformantCapabilities(t)
		in.TrustProfileDigest = &profile.ProfileDigest
	}
	f := newAdmissionFixture(t, func(in *domain.ExecutionAdmissionInput) {
		unattended(in)
		if staleMutate != nil {
			staleMutate(in)
		}
	})
	fresh := newAdmissionFixture(t, func(in *domain.ExecutionAdmissionInput) {
		unattended(in)
		in.BackendConfigurationDigest = supersedeConfigDigest
		in.AdmittedAt = admissionEpoch.Add(time.Hour)
		if freshMutate != nil {
			freshMutate(in)
		}
	}).admission
	path := tempDBPath(t)
	s := openWithFixtureAt(t, path, f, unattendedSupersedeOptions())
	recordTrustProfileRevision(t, s, profile, admissionEpoch)
	if freshConformant {
		seedConformanceFor(t, s, supersedeConfigDigest)
	}
	if host := f.admission.Host(); host != domain.DaemonHostID {
		seedHostConformance(t, s, host, f.admission.BackendConfigurationDigest)
	}
	if host := fresh.Host(); host != domain.DaemonHostID && freshConformant {
		seedHostConformance(t, s, host, fresh.BackendConfigurationDigest)
	}
	if err := recordAdmission(t, s, f.admission); err != nil {
		t.Fatalf("record stale admission: %v", err)
	}
	return supersedeFixture{store: s, path: path, stale: f.admission, fresh: fresh}
}

func (f supersedeFixture) supersede(t *testing.T) error {
	t.Helper()
	return f.store.Write(context.Background(), func(tx *store.WriteTx) error {
		_, err := tx.SupersedeUnstartedExecutionAdmission(context.Background(), f.stale, store.OfferAdmission(f.fresh), nil)
		return err
	})
}

func (f supersedeFixture) requireAdmissions(
	t *testing.T, current domain.ExecutionAdmission, superseded ...domain.ExecutionAdmission,
) {
	t.Helper()
	ctx := context.Background()
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		got, err := tx.GetExecutionAdmissionRecord(ctx, f.stale.InvocationID)
		if err != nil {
			return err
		}
		if got.ID != current.ID {
			t.Errorf("stored admission = %s, want %s", got.ID, current.ID)
		}
		history, err := tx.ListSupersededExecutionAdmissions(ctx, f.stale.InvocationID)
		if err != nil {
			return err
		}
		if len(history) != len(superseded) {
			t.Fatalf("superseded admissions = %d, want %d", len(history), len(superseded))
		}
		for i := range history {
			if history[i].ID != superseded[i].ID {
				t.Errorf("superseded[%d] = %s, want %s", i, history[i].ID, superseded[i].ID)
			}
		}
		every, err := tx.ListRunExecutionAdmissionHistory(ctx, f.stale.RunID)
		if err != nil {
			return err
		}
		want := append(slices.Clone(superseded), current)
		if !slices.EqualFunc(every, want, func(a, b domain.ExecutionAdmission) bool { return a.ID == b.ID }) {
			t.Errorf("run admission history = %+v, want the superseded admissions and then the current one", every)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSupersedeUnstartedExecutionAdmission(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newSupersedeFixture(t, nil, nil, true)
	if err := f.supersede(t); err != nil {
		t.Fatalf("supersede: %v", err)
	}
	f.requireAdmissions(t, f.fresh, f.stale)
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		got, err := tx.GetExecutionAdmission(ctx, f.stale.InvocationID)
		if err != nil {
			return err
		}
		if got.BackendConfigurationDigest != supersedeConfigDigest {
			t.Errorf("re-gated admission binds %s, want %s", got.BackendConfigurationDigest, supersedeConfigDigest)
		}
		return nil
	}); err != nil {
		t.Fatalf("re-gated read of the fresh admission: %v", err)
	}
	if err := recordAdmission(t, f.store, f.fresh); err != nil {
		t.Fatalf("replay of the fresh admission: %v", err)
	}
	if err := recordAdmission(t, f.store, f.stale); !errors.Is(err, store.ErrImmutableConflict) {
		t.Fatalf("replay of the superseded admission = %v, want %v", err, store.ErrImmutableConflict)
	}
}

func TestAnEndedSignInIsReplacedOnlyByItsHostsNewOne(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	digest := func(fill string) domain.Digest { return domain.Digest("sha256:" + strings.Repeat(fill, 64)) }
	identity := domain.AuthIdentity{
		ID: "agy", Provider: domain.AuthProviderGoogle, AccountBinding: "acct-agy",
		AuthStoreMutationLease: true, Enabled: true,
	}
	enrollment := domain.ClientEnrollment{
		ID: "agy/antigravity_cli", AuthIdentityID: identity.ID, HarnessClient: domain.HarnessClientAntigravityCLI,
		Route: "google-antigravity", AuthMethod: domain.AuthMethodCLIHeld,
		CredentialMode: domain.CredentialSubscriptionContained, RefreshStrategy: domain.RefreshExternal,
		AccountBinding: identity.AccountBinding,
	}
	profile := testTrustProfile(t, "owner/repo", 424242)
	signedIn := func(generation int) admissionFixture {
		f := newAdmissionFixture(t, func(in *domain.ExecutionAdmissionInput) {
			inputs, err := domain.NewStageInputSnapshot(domain.StageInputSnapshotInput{
				InputDigest: digest("1"), SpecificationDigest: digest("2"),
				PromptPackageDigest: digest("3"), PolicyDigest: digest("4"),
				VendorInstructions: &domain.VendorInstructionSnapshot{
					Vendor: domain.AgentVendorAntigravity, Delivery: domain.VendorInstructionDeliveryAppendFile,
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			in.InputDigest, in.SpecDigest, in.PolicyDigest, in.StageInputs = digest("1"), digest("2"), digest("4"), &inputs
			in.OperatingMode, in.Capabilities = domain.ModeUnattended, conformantCapabilities(t)
			in.TrustProfileDigest, in.AuthIdentityID = &profile.ProfileDigest, &identity.ID
			in.AdmittedAt = admissionEpoch.Add(time.Duration(generation) * time.Hour)
			in.AgentBinding = &domain.AdmissionAgentBinding{
				AgentDigest: digest("a"), LaunchDigest: digest("b"), LineupRevision: digest("c"), TreatmentDigest: digest("d"),
				PricingRevision: "pricing-2026-01", EnrollmentID: enrollment.ID, EnrollmentGeneration: generation,
				AuthStoreVolume: "agy-home", EffectiveEgress: []string{"antigravity.example"},
			}
		})
		f.run.SpecDigest, f.run.PolicyDigest = digest("2"), digest("4")
		return f
	}
	first, second := signedIn(1), signedIn(2)
	f := supersedeFixture{path: tempDBPath(t), stale: first.admission, fresh: second.admission}
	f.store = openWithFixtureAt(t, f.path, first, unattendedSupersedeOptions())
	recordTrustProfileRevision(t, f.store, profile, admissionEpoch)
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.RecordAuthIdentity(ctx, identity, admissionEpoch); err != nil {
			return err
		}
		return tx.RecordClientEnrollment(ctx, enrollment, admissionEpoch)
	}); err != nil {
		t.Fatal(err)
	}
	signIn := func(at time.Time) {
		storetest.SignInAntigravity(
			t, f.store, enrollment.ID, domain.DaemonHostID, "agy-home", at, domain.AllAntigravityCallKinds...)
	}
	signIn(admissionEpoch)
	if err := recordAdmission(t, f.store, first.admission); err != nil {
		t.Fatalf("admit on the first sign-in: %v", err)
	}
	sameSignIn := f
	again := signedIn(1).admission
	again.AdmittedAt = admissionEpoch.Add(90 * time.Minute)
	id, err := again.ComputeID()
	if err != nil {
		t.Fatal(err)
	}
	again.ID = id
	sameSignIn.fresh = again
	if err := sameSignIn.supersede(t); !errors.Is(err, store.ErrAdmissionNotSupersedable) {
		t.Fatalf("supersede under the same sign-in = %v, want ErrAdmissionNotSupersedable", err)
	}
	signIn(admissionEpoch.Add(time.Hour))
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		return tx.RequireHostSignIn(ctx, f.stale)
	}); !errors.Is(err, domain.ErrNoAntigravitySignIn) {
		t.Fatalf("recovery check of the ended sign-in = %v, want ErrNoAntigravitySignIn", err)
	}
	if err := f.supersede(t); err != nil {
		t.Fatalf("supersede under the new sign-in: %v", err)
	}
	f.requireAdmissions(t, f.fresh, f.stale)

	signIn(admissionEpoch.Add(3 * time.Hour))
	offAntigravity := signedIn(4).admission
	offAntigravity.AgentBinding = nil
	if offAntigravity.ID, err = offAntigravity.ComputeID(); err != nil {
		t.Fatal(err)
	}
	moved := f
	moved.stale, moved.fresh = f.fresh, offAntigravity
	if err := moved.supersede(t); err != nil {
		t.Fatalf("supersede off an ended sign-in onto another credential: %v", err)
	}
	moved.requireAdmissions(t, offAntigravity, f.stale, f.fresh)
}

func TestSupersedeRefusesWaiverOnLaterOffer(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	profile := testTrustProfile(t, "owner/repo", 424242)
	const staleConfigDigest = domain.Digest("sha256:1111111111111111111111111111111111111111111111111111111111111111")
	buildOffer := func(
		host domain.ExecutionHostID, digest domain.Digest, admittedAt time.Time, waiver *domain.BackupEncryptionWaiver,
	) domain.ExecutionAdmission {
		t.Helper()
		return newAdmissionFixture(t, func(in *domain.ExecutionAdmissionInput) {
			in.Backend = string(domain.BackendCordonedHostProcess)
			in.Capabilities = domain.CordonedCapabilities()
			in.BackendConfigurationDigest = digest
			in.OperatingMode = domain.ModeUnattended
			in.EgressProfile = domain.EgressHostOpen
			in.TrustProfileDigest = &profile.ProfileDigest
			in.BackupEncryptionWaiver = waiver
			in.ExecutionHostID = host
			in.AdmittedAt = admittedAt
		}).admission
	}
	base := newAdmissionFixture(t, nil)
	stale := buildOffer(domain.DaemonHostID, staleConfigDigest, admissionEpoch, nil)
	path := tempDBPath(t)
	s := storetest.Open(t, path, unattendedSupersedeOptions())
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
		return tx.AddExecutionHost(ctx, extraExecutionHost("a-studio", "studio"))
	}); err != nil {
		t.Fatalf("seed store: %v", err)
	}
	recordTrustProfileRevision(t, s, profile, admissionEpoch)
	proveCordoned := func(host domain.ExecutionHostID, digest domain.Digest) {
		t.Helper()
		record, err := domain.NewBackendConformance(domain.BackendConformanceInput{
			Backend:             domain.BackendCordonedHostProcess,
			Outcome:             domain.ConformancePassed,
			ConfigurationDigest: digest,
			Capabilities:        domain.CordonedCapabilities(),
			ProvedAt:            admissionEpoch,
		})
		if err != nil {
			t.Fatalf("NewBackendConformance: %v", err)
		}
		recordConformanceOn(t, s, host, record)
	}
	proveCordoned(domain.DaemonHostID, staleConfigDigest)
	if err := recordAdmission(t, s, stale); err != nil {
		t.Fatalf("record stale admission: %v", err)
	}
	proveCordoned(domain.DaemonHostID, supersedeConfigDigest)
	proveCordoned("a-studio", supersedeConfigDigest)
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		_, err := tx.SetExecutionHostCondition(
			ctx, domain.DaemonHostID, domain.ExecutionHostMemoryPressure, admissionEpoch,
		)
		return err
	}); err != nil {
		t.Fatalf("set memory pressure: %v", err)
	}

	f := supersedeFixture{store: s, path: path, stale: stale}
	freshAt := admissionEpoch.Add(time.Hour)
	waiverA := &domain.BackupEncryptionWaiver{RepositoryID: 424242, Reason: "phase 1a.2 supervised runs"}
	waiverB := &domain.BackupEncryptionWaiver{RepositoryID: 424242, Reason: "phase 1a.2 supervised runs"}

	mixed := store.AdmissionOffers{
		Admissions: []domain.ExecutionAdmission{
			buildOffer(domain.DaemonHostID, supersedeConfigDigest, freshAt, nil),
			buildOffer("a-studio", supersedeConfigDigest, freshAt, waiverA),
		},
	}
	var chosen domain.ExecutionAdmission
	err := s.Write(ctx, func(tx *store.WriteTx) error {
		var err error
		chosen, err = tx.SupersedeUnstartedExecutionAdmission(ctx, stale, mixed, nil)
		return err
	})
	if !errors.Is(err, store.ErrInvalidAdmissionOffers) {
		t.Fatalf("supersede mixed-waiver offers = (%s on %q, %v), want %v",
			chosen.ID, chosen.Host(), err, store.ErrInvalidAdmissionOffers)
	}
	f.requireAdmissions(t, stale)

	uniform := store.AdmissionOffers{
		Admissions: []domain.ExecutionAdmission{
			buildOffer(domain.DaemonHostID, supersedeConfigDigest, freshAt, waiverA),
			buildOffer("a-studio", supersedeConfigDigest, freshAt, waiverB),
		},
	}
	err = s.Write(ctx, func(tx *store.WriteTx) error {
		_, err := tx.SupersedeUnstartedExecutionAdmission(ctx, stale, uniform, nil)
		return err
	})
	if !errors.Is(err, domain.ErrBackupEncryptionWaiverUnsupported) {
		t.Fatalf("supersede uniform-waiver offers = %v, want %v",
			err, domain.ErrBackupEncryptionWaiverUnsupported)
	}
	f.requireAdmissions(t, stale)
}

func (f supersedeFixture) storedHostColumn(t *testing.T) string {
	t.Helper()
	raw, err := sql.Open("sqlite", f.path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }()
	var host string
	if err := raw.QueryRowContext(t.Context(),
		`SELECT execution_host_id FROM execution_admissions WHERE invocation_id = ?`,
		string(f.stale.InvocationID)).Scan(&host); err != nil {
		t.Fatal(err)
	}
	return host
}

func TestExecutionAdmissionHostColumn(t *testing.T) {
	t.Parallel()
	withHost := func(host domain.ExecutionHostID) func(*domain.ExecutionAdmissionInput) {
		return func(in *domain.ExecutionAdmissionInput) { in.ExecutionHostID = host }
	}
	for name, tc := range map[string]struct {
		stale, fresh             func(*domain.ExecutionAdmissionInput)
		recorded, afterSupersede domain.ExecutionHostID
	}{
		"no host, then a host": {nil, withHost("mac-studio"), domain.DaemonHostID, "mac-studio"},
		"a host, then none":    {withHost("mac-studio"), nil, "mac-studio", domain.DaemonHostID},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newSupersedeFixture(t, tc.stale, tc.fresh, true)
			if got := f.storedHostColumn(t); got != string(tc.recorded) {
				t.Fatalf("recorded admission host column = %q, want %q", got, tc.recorded)
			}
			if err := f.supersede(t); err != nil {
				t.Fatalf("supersede: %v", err)
			}
			if got := f.storedHostColumn(t); got != string(tc.afterSupersede) {
				t.Fatalf("superseding admission host column = %q, want %q", got, tc.afterSupersede)
			}
		})
	}
}

func TestSupersedeAcceptsAnotherHostUnderTheSameConfiguration(t *testing.T) {
	t.Parallel()
	var staleDigest domain.Digest
	f := newSupersedeFixture(t, func(in *domain.ExecutionAdmissionInput) {
		staleDigest = in.BackendConfigurationDigest
	}, func(in *domain.ExecutionAdmissionInput) {
		in.ExecutionHostID = "mac-studio"
		in.BackendConfigurationDigest = staleDigest
	}, true)
	if err := f.supersede(t); err != nil {
		t.Fatalf("supersede onto another host under the same configuration: %v", err)
	}
	if got := f.storedHostColumn(t); got != "mac-studio" {
		t.Fatalf("superseding admission host column = %q, want mac-studio", got)
	}
}

func TestSupersedeRefusesAFreshAdmissionNewAdmissionGatesRefuse(t *testing.T) {
	t.Parallel()
	f := newSupersedeFixture(t, nil, nil, false)
	if err := f.supersede(t); !errors.Is(err, store.ErrBackendNotConformant) {
		t.Fatalf("supersede under an unproved configuration = %v, want %v", err, store.ErrBackendNotConformant)
	}
	f.requireAdmissions(t, f.stale)
}

func TestSupersedeRefusesAnythingButAnUnstartedReconfiguredAttempt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name     string
		stale    func(*domain.ExecutionAdmissionInput)
		fresh    func(*domain.ExecutionAdmissionInput)
		started  func(*testing.T, *store.Store, domain.ExecutionAdmission)
		mismatch bool
	}{
		{name: "attended stored admission", stale: func(in *domain.ExecutionAdmissionInput) {
			in.OperatingMode = domain.ModeAttendedDev
			in.TrustProfileDigest = nil
			in.Capabilities = domain.NewCapabilitySnapshot(domain.CapDetachableWorkspace, domain.CapPostExitExport)
		}},
		{name: "same configuration", fresh: func(in *domain.ExecutionAdmissionInput) {
			in.BackendConfigurationDigest = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
		}},
		{name: "another invocation", fresh: func(in *domain.ExecutionAdmissionInput) { in.InvocationID = "inv-2" }},
		{name: "another run", fresh: func(in *domain.ExecutionAdmissionInput) { in.RunID = "run-2" }},
		{name: "another stage", fresh: func(in *domain.ExecutionAdmissionInput) { in.StageID = "stage-2" }},
		{name: "another attempt", fresh: func(in *domain.ExecutionAdmissionInput) { in.AttemptID = "attempt-2" }},
		{name: "another base", fresh: func(in *domain.ExecutionAdmissionInput) { in.Base.BaseSHA = "feedface" }},
		{name: "not the stored admission", mismatch: true},
		{name: "export recorded", started: func(t *testing.T, s *store.Store, a domain.ExecutionAdmission) {
			recordAdmissionExport(t, s, a)
		}},
		{name: "outcome recorded", started: func(t *testing.T, s *store.Store, a domain.ExecutionAdmission) {
			t.Helper()
			if err := s.Write(ctx, func(tx *store.WriteTx) error {
				return tx.RecordExecutionOutcome(ctx, domain.ExecutionOutcome{
					InvocationID: a.InvocationID, AdmissionID: a.ID,
					Status: domain.ExecutionOutcomeFailed, Cause: domain.FailureCauseUnknown,
					Summary: "writer failed", RecordedAt: admissionEpoch.Add(time.Minute),
				})
			}); err != nil {
				t.Fatalf("record outcome: %v", err)
			}
		}},
		{name: "import started", started: func(t *testing.T, s *store.Store, a domain.ExecutionAdmission) {
			t.Helper()
			if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
				return tx.RecordCurrentImportStart(ctx, domain.CurrentImportStart{
					InvocationID: a.InvocationID, AdmissionID: a.ID,
				})
			}); err != nil {
				t.Fatalf("record import start: %v", err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newSupersedeFixture(t, tc.stale, tc.fresh, true)
			stored := f.stale
			if tc.started != nil {
				tc.started(t, f.store, f.stale)
			}
			if tc.mismatch {
				f.stale = newAdmissionFixture(t, func(in *domain.ExecutionAdmissionInput) {
					in.OperatingMode = domain.ModeUnattended
					in.Capabilities = conformantCapabilities(t)
					in.TrustProfileDigest = stored.TrustProfileDigest
					in.Workspace = "ws-other"
				}).admission
			}
			if err := f.supersede(t); !errors.Is(err, store.ErrAdmissionNotSupersedable) {
				t.Fatalf("supersede = %v, want %v", err, store.ErrAdmissionNotSupersedable)
			}
			f.stale = stored
			f.requireAdmissions(t, stored)
		})
	}
}
