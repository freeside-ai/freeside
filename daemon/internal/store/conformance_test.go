package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

// openUnattendedNoConformance seeds everything an unattended admission needs
// except the backend-conformance record, so each test controls the
// conformance state it gates against.
func openUnattendedNoConformance(t *testing.T) (*store.Store, admissionFixture) {
	t.Helper()
	ctx := context.Background()
	f := unattendedAdmissionFixture(t)
	s := storetest.Open(t, tempDBPath(t), unattendedOptions())
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutRun(ctx, f.run); err != nil {
			return err
		}
		return tx.RecordAuthIdentity(ctx, f.identity, admissionEpoch)
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	seedTrustProfile(t, s, f.admission.Base.Repo, f.admission.Base.RepositoryID)
	return s, f
}

func recordConformance(t *testing.T, s *store.Store, record domain.BackendConformance) uint64 {
	t.Helper()
	var generation uint64
	if err := s.WriteInternal(context.Background(), func(tx *store.InternalTx) error {
		var err error
		generation, err = tx.RecordBackendConformance(context.Background(), domain.DaemonHostID, record)
		return err
	}); err != nil {
		t.Fatalf("RecordBackendConformance: %v", err)
	}
	return generation
}

func conformanceAt(t *testing.T, outcome domain.ConformanceOutcome,
	caps domain.CapabilitySnapshot, at time.Time,
) domain.BackendConformance {
	t.Helper()
	record, err := domain.NewBackendConformance(domain.BackendConformanceInput{
		Backend: domain.BackendFreshVMReadOnlyVolumeHandoff, Outcome: outcome,
		ConfigurationDigest: "sha256:1111111111111111111111111111111111111111111111111111111111111111",
		Capabilities:        caps, ProvedAt: at,
	})
	if err != nil {
		t.Fatalf("NewBackendConformance: %v", err)
	}
	return record
}

// configurationB is a second ward configuration: another writer image's
// digest beside conformanceAt's.
const configurationB domain.Digest = "sha256:2222222222222222222222222222222222222222222222222222222222222222"

// conformanceFor is conformanceAt for configuration digest.
func conformanceFor(t *testing.T, outcome domain.ConformanceOutcome,
	caps domain.CapabilitySnapshot, digest domain.Digest, at time.Time,
) domain.BackendConformance {
	t.Helper()
	record := conformanceAt(t, outcome, caps, at)
	record.ConfigurationDigest = digest
	if err := record.Validate(); err != nil {
		t.Fatalf("conformance for %s: %v", digest, err)
	}
	return record
}

// underConfiguration is admission rebound to configuration digest, as an
// attempt on another writer image is admitted.
func underConfiguration(admission domain.ExecutionAdmission, digest domain.Digest) domain.ExecutionAdmission {
	admission.BackendConfigurationDigest = digest
	return admission
}

// TestUnattendedAdmissionRequiresBackendConformance is #320's write-boundary
// gate end to end: no record fails closed, a failed record fails closed, a
// passed record admits, a failed append supersedes the pass and refuses even
// a byte-identical replay, and the lapse never makes the recorded admission
// unreadable.
func TestUnattendedAdmissionRequiresBackendConformance(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, f := openUnattendedNoConformance(t)

	if err := recordAdmission(t, s, f.admission); !errors.Is(err, store.ErrBackendNotConformant) {
		t.Fatalf("admission with no conformance record = %v, want %v", err, store.ErrBackendNotConformant)
	}

	failed := conformanceAt(t, domain.ConformanceFailed, nil, admissionEpoch)
	if got := recordConformance(t, s, failed); got != 1 {
		t.Fatalf("first generation = %d, want 1", got)
	}
	if err := recordAdmission(t, s, f.admission); !errors.Is(err, store.ErrBackendNotConformant) {
		t.Fatalf("admission under a failed record = %v, want %v", err, store.ErrBackendNotConformant)
	}

	passed := conformanceAt(t, domain.ConformancePassed, conformantCapabilities(t), admissionEpoch.Add(time.Minute))
	if got := recordConformance(t, s, passed); got != 2 {
		t.Fatalf("second generation = %d, want 2", got)
	}
	if err := recordAdmission(t, s, f.admission); err != nil {
		t.Fatalf("admission under a passed record: %v", err)
	}

	// A later failed pass supersedes the passed record under the same
	// latest-wins discipline as ward's in-memory generation guard, and a
	// byte-identical replay of the already-stored admission refuses rather
	// than converging (the RequireUnattendedAdmissible ordering rationale).
	superseding := conformanceAt(t, domain.ConformanceFailed, nil, admissionEpoch.Add(2*time.Minute))
	recordConformance(t, s, superseding)
	if err := recordAdmission(t, s, f.admission); !errors.Is(err, store.ErrBackendNotConformant) {
		t.Fatalf("replayed admission after a failed pass = %v, want %v", err, store.ErrBackendNotConformant)
	}

	// The lapse stops new admission, never reading history: the stored
	// admission still reconstructs (the frozen-admission decision, #301).
	var got domain.ExecutionAdmission
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		got, err = tx.GetExecutionAdmission(ctx, f.admission.InvocationID)
		return err
	}); err != nil {
		t.Fatalf("reconstruction after conformance lapse: %v", err)
	}
	if got.ID != f.admission.ID {
		t.Fatalf("reconstructed admission = %q, want %q", got.ID, f.admission.ID)
	}
}

// TestUnattendedAdmissionRefusedDuringPendingRecheck pins the begin-marker
// half: a recheck's superseding marker stops the previous passed row
// admitting for as long as the recheck is pending, closing the gap between a
// spawn-time snapshot freeze and the admission write.
func TestUnattendedAdmissionRefusedDuringPendingRecheck(t *testing.T) {
	t.Parallel()
	s, f := openUnattendedNoConformance(t)
	recordConformance(t, s, conformanceAt(t, domain.ConformancePassed, conformantCapabilities(t), admissionEpoch))
	recordConformance(t, s, conformanceAt(t, domain.ConformanceSuperseded, nil, admissionEpoch.Add(time.Minute)))
	if err := recordAdmission(t, s, f.admission); !errors.Is(err, store.ErrBackendNotConformant) {
		t.Fatalf("admission during a pending recheck = %v, want %v", err, store.ErrBackendNotConformant)
	}
}

// TestUnattendedAdmissionExceedingConformanceRefused pins the over-claim
// half: a snapshot wider than the backend's proven declaration is refused at
// the write boundary even though it clears the configured floor.
func TestUnattendedAdmissionExceedingConformanceRefused(t *testing.T) {
	t.Parallel()
	s, f := openUnattendedNoConformance(t)

	proven := domain.NewCapabilitySnapshot(domain.CapPostExitExport)
	recordConformance(t, s, conformanceAt(t, domain.ConformancePassed, proven, admissionEpoch))

	if err := recordAdmission(t, s, f.admission); !errors.Is(err, domain.ErrAdmissionExceedsConformance) {
		t.Fatalf("admission beyond the proven declaration = %v, want %v",
			err, domain.ErrAdmissionExceedsConformance)
	}
}

// TestUnattendedAdmissionRequiresTheCurrentBackendConfiguration closes the
// cross-daemon race: a still-running daemon configured for A may not combine
// its in-memory capability declaration with the newest durable proof for B.
func TestUnattendedAdmissionIgnoresAnotherConfigurationsProof(t *testing.T) {
	t.Parallel()
	s, f := openUnattendedNoConformance(t)
	recordConformance(t, s, conformanceAt(
		t, domain.ConformancePassed, conformantCapabilities(t), admissionEpoch))
	if err := recordAdmission(t, s, f.admission); err != nil {
		t.Fatalf("record admission under configuration A: %v", err)
	}
	// A newer row for configuration B, passed or failed, is not A's
	// declaration: the admission under A replays against A's own newest row.
	for _, outcome := range []domain.ConformanceOutcome{domain.ConformancePassed, domain.ConformanceFailed} {
		var caps domain.CapabilitySnapshot
		if outcome == domain.ConformancePassed {
			caps = conformantCapabilities(t)
		}
		recordConformance(t, s, conformanceFor(t, outcome, caps, configurationB, admissionEpoch))
		if err := s.Read(context.Background(), func(tx *store.ReadTx) error {
			admission, err := tx.GetExecutionAdmission(context.Background(), f.admission.InvocationID)
			if err != nil {
				return err
			}
			return tx.RequireBackendConformant(context.Background(), admission)
		}); err != nil {
			t.Fatalf("replayed admission for configuration A under a newer %s row for B = %v, want nil", outcome, err)
		}
	}
}

// TestUnattendedAdmissionAdmitsEitherProvenConfiguration is #3211's core
// store rule: with passed rows for configurations A and B, an admission
// under either admits, whichever row is newer.
func TestUnattendedAdmissionAdmitsEitherProvenConfiguration(t *testing.T) {
	t.Parallel()
	s, f := openUnattendedNoConformance(t)
	underA := f.admission
	underB := underConfiguration(f.admission, configurationB)
	recordConformance(t, s, conformanceAt(t, domain.ConformancePassed, conformantCapabilities(t), admissionEpoch))
	recordConformance(t, s, conformanceFor(t, domain.ConformancePassed, conformantCapabilities(t),
		configurationB, admissionEpoch.Add(time.Minute)))
	for _, newer := range []string{"B", "A"} {
		if newer == "A" {
			recordConformance(t, s, conformanceAt(t, domain.ConformancePassed, conformantCapabilities(t),
				admissionEpoch.Add(2*time.Minute)))
		}
		if err := requireConformance(t, s, underA); err != nil {
			t.Fatalf("admit under A with %s newer = %v, want nil", newer, err)
		}
		if err := requireConformance(t, s, underB); err != nil {
			t.Fatalf("admit under B with %s newer = %v, want nil", newer, err)
		}
	}
}

// TestConfigurationRefusalLeavesOthersAdmitting keeps every refusal scoped to
// its own configuration: no row, a failed row, or a superseding marker for A
// refuses A, and B's passed row keeps B admitting throughout.
func TestConfigurationRefusalLeavesOthersAdmitting(t *testing.T) {
	t.Parallel()
	s, f := openUnattendedNoConformance(t)
	underA := f.admission
	underB := underConfiguration(f.admission, configurationB)
	recordConformance(t, s, conformanceFor(t, domain.ConformancePassed, conformantCapabilities(t),
		configurationB, admissionEpoch))
	check := func(state string) {
		t.Helper()
		if err := requireConformance(t, s, underA); !errors.Is(err, store.ErrBackendNotConformant) {
			t.Fatalf("admit under A with %s = %v, want %v", state, err, store.ErrBackendNotConformant)
		}
		if err := requireConformance(t, s, underB); err != nil {
			t.Fatalf("admit under B with A %s = %v, want nil", state, err)
		}
	}
	check("no row")
	recordConformance(t, s, conformanceAt(t, domain.ConformancePassed, conformantCapabilities(t),
		admissionEpoch.Add(time.Minute)))
	recordConformance(t, s, conformanceAt(t, domain.ConformanceFailed, nil, admissionEpoch.Add(2*time.Minute)))
	check("a failed row")
	recordConformance(t, s, conformanceAt(t, domain.ConformancePassed, conformantCapabilities(t),
		admissionEpoch.Add(3*time.Minute)))
	recordConformance(t, s, conformanceAt(t, domain.ConformanceSuperseded, nil, admissionEpoch.Add(4*time.Minute)))
	check("a superseding marker")
}

// authenticateConformance re-gates an already-recorded admission through the
// tolerant authenticate path (AuthenticateBackendConformant); requireConformance
// runs the strict mint path (RequireBackendConformant). The two share a core
// and differ only in how a same-configuration supersession marker is treated.
func authenticateConformance(t *testing.T, s *store.Store, admission domain.ExecutionAdmission) error {
	t.Helper()
	return s.Read(context.Background(), func(tx *store.ReadTx) error {
		return tx.AuthenticateBackendConformant(context.Background(), admission)
	})
}

func requireConformance(t *testing.T, s *store.Store, admission domain.ExecutionAdmission) error {
	t.Helper()
	return s.Read(context.Background(), func(tx *store.ReadTx) error {
		return tx.RequireBackendConformant(context.Background(), admission)
	})
}

// TestAuthenticateToleratesSameConfigurationRecheck is issue #761's core: an
// already-admitted invocation re-authenticates across its own daemon's startup
// re-proof of the same configuration (a supersession marker for the admission's
// digest) by re-binding to the passed proof the marker superseded. The mint
// gate stays strict against the identical state, so unadmitted work still holds
// out the window.
func TestAuthenticateToleratesSameConfigurationRecheck(t *testing.T) {
	t.Parallel()
	s, f := openUnattendedNoConformance(t)
	recordConformance(t, s, conformanceAt(t, domain.ConformancePassed, conformantCapabilities(t), admissionEpoch))
	recordConformance(t, s, conformanceAt(t, domain.ConformanceSuperseded, nil, admissionEpoch.Add(time.Minute)))

	if err := authenticateConformance(t, s, f.admission); err != nil {
		t.Fatalf("authenticate during a same-configuration recheck = %v, want nil", err)
	}
	if err := requireConformance(t, s, f.admission); !errors.Is(err, store.ErrBackendNotConformant) {
		t.Fatalf("mint during a same-configuration recheck = %v, want %v", err, store.ErrBackendNotConformant)
	}
}

// TestAuthenticateSupersessionPreservesCeiling proves the recovered proof, not
// the capability-nil marker, supplies the ceiling: an admission wider than the
// superseded proof is refused as an over-claim, never silently authenticated by
// a dropped ceiling.
func TestAuthenticateSupersessionPreservesCeiling(t *testing.T) {
	t.Parallel()
	s, f := openUnattendedNoConformance(t)
	proven := domain.NewCapabilitySnapshot(domain.CapPostExitExport)
	recordConformance(t, s, conformanceAt(t, domain.ConformancePassed, proven, admissionEpoch))
	recordConformance(t, s, conformanceAt(t, domain.ConformanceSuperseded, nil, admissionEpoch.Add(time.Minute)))

	if err := authenticateConformance(t, s, f.admission); !errors.Is(err, domain.ErrAdmissionExceedsConformance) {
		t.Fatalf("authenticate beyond the superseded proof = %v, want %v",
			err, domain.ErrAdmissionExceedsConformance)
	}
}

// TestAuthenticateIgnoresAnotherConfigurationsMarker: a recheck of another
// configuration is not a change to this one, so passed(A), superseded(B)
// leaves an admission under A authenticated (and A still mints). Whether
// this process could still run A is the admission authority's check.
func TestAuthenticateIgnoresAnotherConfigurationsMarker(t *testing.T) {
	t.Parallel()
	s, f := openUnattendedNoConformance(t)
	recordConformance(t, s, conformanceAt(t, domain.ConformancePassed, conformantCapabilities(t), admissionEpoch))
	recordConformance(t, s, conformanceFor(t, domain.ConformanceSuperseded, nil,
		configurationB, admissionEpoch.Add(time.Minute)))

	if err := authenticateConformance(t, s, f.admission); err != nil {
		t.Fatalf("authenticate A under a recheck of B = %v, want nil", err)
	}
	if err := requireConformance(t, s, f.admission); err != nil {
		t.Fatalf("mint A under a recheck of B = %v, want nil", err)
	}
}

// TestAuthenticateRefusesFailedSameConfiguration keeps a failed proof fatal:
// tolerance is scoped to the supersession marker a recheck-in-progress writes,
// never a completed failure, which is a real non-conformance.
func TestAuthenticateRefusesFailedSameConfiguration(t *testing.T) {
	t.Parallel()
	s, f := openUnattendedNoConformance(t)
	recordConformance(t, s, conformanceAt(t, domain.ConformancePassed, conformantCapabilities(t), admissionEpoch))
	recordConformance(t, s, conformanceAt(t, domain.ConformanceFailed, nil, admissionEpoch.Add(time.Minute)))

	if err := authenticateConformance(t, s, f.admission); !errors.Is(err, store.ErrBackendNotConformant) {
		t.Fatalf("authenticate under a failed same-configuration proof = %v, want %v",
			err, store.ErrBackendNotConformant)
	}
}

// TestAuthenticateRefusesSupersessionWithoutPriorPass keeps tolerance closed
// when the marker superseded no passed proof this admission may re-bind to.
func TestAuthenticateRefusesSupersessionWithoutPriorPass(t *testing.T) {
	t.Parallel()
	s, f := openUnattendedNoConformance(t)
	recordConformance(t, s, conformanceAt(t, domain.ConformanceSuperseded, nil, admissionEpoch))

	if err := authenticateConformance(t, s, f.admission); !errors.Is(err, store.ErrBackendNotConformant) {
		t.Fatalf("authenticate with no prior passed proof = %v, want %v",
			err, store.ErrBackendNotConformant)
	}
}

// TestAuthenticateRefusesInterveningFailedProof keeps a failed re-proof fatal
// even when an older pass survives in the log: passed, superseded, failed,
// superseded. Re-binding to the older pass over the intervening failure would
// authenticate an already-admitted invocation against a declaration that
// failure invalidated (a fail-open the mint gate refuses), so tolerance must
// re-bind to the declaration the marker superseded, which failed.
func TestAuthenticateRefusesInterveningFailedProof(t *testing.T) {
	t.Parallel()
	s, f := openUnattendedNoConformance(t)
	recordConformance(t, s, conformanceAt(t, domain.ConformancePassed, conformantCapabilities(t), admissionEpoch))
	recordConformance(t, s, conformanceAt(t, domain.ConformanceSuperseded, nil, admissionEpoch.Add(time.Minute)))
	recordConformance(t, s, conformanceAt(t, domain.ConformanceFailed, nil, admissionEpoch.Add(2*time.Minute)))
	recordConformance(t, s, conformanceAt(t, domain.ConformanceSuperseded, nil, admissionEpoch.Add(3*time.Minute)))

	if err := authenticateConformance(t, s, f.admission); !errors.Is(err, store.ErrBackendNotConformant) {
		t.Fatalf("authenticate over an intervening failed re-proof = %v, want %v",
			err, store.ErrBackendNotConformant)
	}
}

// TestAuthenticateToleratesRecheckAcrossAnotherConfigurationsPass:
// passed(A), passed(B), superseded(A). The A marker superseded A's own
// newest row, the A pass, and B's row in between is not in A's history, so
// the admission under A stays authenticated through the recheck while the
// mint gate holds out new work on A.
func TestAuthenticateToleratesRecheckAcrossAnotherConfigurationsPass(t *testing.T) {
	t.Parallel()
	s, f := openUnattendedNoConformance(t)
	recordConformance(t, s, conformanceAt(t, domain.ConformancePassed, conformantCapabilities(t), admissionEpoch))
	recordConformance(t, s, conformanceFor(t, domain.ConformancePassed, conformantCapabilities(t),
		configurationB, admissionEpoch.Add(time.Minute)))
	recordConformance(t, s, conformanceAt(t, domain.ConformanceSuperseded, nil, admissionEpoch.Add(2*time.Minute)))

	if err := authenticateConformance(t, s, f.admission); err != nil {
		t.Fatalf("authenticate A's recheck across B's pass = %v, want nil", err)
	}
	if err := requireConformance(t, s, f.admission); !errors.Is(err, store.ErrBackendNotConformant) {
		t.Fatalf("mint during A's recheck = %v, want %v", err, store.ErrBackendNotConformant)
	}
}

// TestAuthenticateRefusesRestartStackedSupersession refuses when a restart
// mid-recheck stacks two markers: passed, superseded, superseded. The row the
// newest marker superseded is itself a marker, so the passing declaration was
// already cleared and no completed pass is current. Tolerance re-binds only to
// an immediately-preceding pass; here it refuses and the engine holds the run
// until the re-proof completes, which is conservative but never a fail-open.
func TestAuthenticateRefusesRestartStackedSupersession(t *testing.T) {
	t.Parallel()
	s, f := openUnattendedNoConformance(t)
	recordConformance(t, s, conformanceAt(t, domain.ConformancePassed, conformantCapabilities(t), admissionEpoch))
	recordConformance(t, s, conformanceAt(t, domain.ConformanceSuperseded, nil, admissionEpoch.Add(time.Minute)))
	recordConformance(t, s, conformanceAt(t, domain.ConformanceSuperseded, nil, admissionEpoch.Add(2*time.Minute)))

	if err := authenticateConformance(t, s, f.admission); !errors.Is(err, store.ErrBackendNotConformant) {
		t.Fatalf("authenticate across a restart-stacked recheck = %v, want %v",
			err, store.ErrBackendNotConformant)
	}
}

// TestAuthenticateRefusesStackedMarkersAcrossAnotherConfiguration keeps a
// stacked marker fatal when another configuration's rows sit between the two:
// passed(A), superseded(A), passed(B), superseded(B), superseded(A). The row
// the newest A marker superseded is A's earlier marker, so A's pass was
// already cleared and no completed pass authorizes A. B's rows neither
// rescue nor hide that. A lone B marker after an A pass, by contrast, leaves
// A authenticated (TestAuthenticateIgnoresAnotherConfigurationsMarker).
func TestAuthenticateRefusesStackedMarkersAcrossAnotherConfiguration(t *testing.T) {
	t.Parallel()
	s, f := openUnattendedNoConformance(t)
	recordConformance(t, s, conformanceAt(t, domain.ConformancePassed, conformantCapabilities(t), admissionEpoch))
	recordConformance(t, s, conformanceAt(t, domain.ConformanceSuperseded, nil, admissionEpoch.Add(time.Minute)))
	recordConformance(t, s, conformanceFor(t, domain.ConformancePassed, conformantCapabilities(t),
		configurationB, admissionEpoch.Add(2*time.Minute)))
	recordConformance(t, s, conformanceFor(t, domain.ConformanceSuperseded, nil,
		configurationB, admissionEpoch.Add(3*time.Minute)))
	recordConformance(t, s, conformanceAt(t, domain.ConformanceSuperseded, nil, admissionEpoch.Add(4*time.Minute)))

	if err := authenticateConformance(t, s, f.admission); !errors.Is(err, store.ErrBackendNotConformant) {
		t.Fatalf("authenticate across A's stacked markers = %v, want %v",
			err, store.ErrBackendNotConformant)
	}
}

// TestAttendedAdmissionNeedsNoConformance is the owner-ratified scope
// reading: §5.7 admits a weaker, unproven runner class for attended_dev, so
// the conformance gate applies to unattended admission only.
func TestAttendedAdmissionNeedsNoConformance(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newAdmissionFixture(t, nil)
	s := storetest.Open(t, tempDBPath(t), store.Options{AdmissionFloors: attendedFloors()})
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutRun(ctx, f.run); err != nil {
			return err
		}
		return tx.RecordAuthIdentity(ctx, f.identity, admissionEpoch)
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := recordAdmission(t, s, f.admission); err != nil {
		t.Fatalf("attended admission with no conformance record: %v", err)
	}
}

// TestRecordBackendConformanceRefusals is the accept-side boundary: a record
// the domain would not validate, an over-claim constructed directly rather
// than through the cooperative constructor, and a caller-supplied generation
// are all refused before the row exists.
func TestRecordBackendConformanceRefusals(t *testing.T) {
	t.Parallel()
	s, _ := openUnattendedNoConformance(t)
	record := func(c domain.BackendConformance) error {
		return s.WriteInternal(context.Background(), func(tx *store.InternalTx) error {
			_, err := tx.RecordBackendConformance(context.Background(), domain.DaemonHostID, c)
			return err
		})
	}

	overclaim := domain.BackendConformance{
		Backend:             domain.BackendFreshVMReadOnlyVolumeHandoff,
		Outcome:             domain.ConformancePassed,
		ConfigurationDigest: "sha256:1111111111111111111111111111111111111111111111111111111111111111",
		Capabilities: domain.NewCapabilitySnapshot(
			domain.CapPostExitExport, domain.CapCredentialVolumeDetach),
		ProvedAt: admissionEpoch,
	}
	if err := record(overclaim); !errors.Is(err, domain.ErrConformanceOverclaim) {
		t.Errorf("over-claiming record = %v, want %v", err, domain.ErrConformanceOverclaim)
	}

	unknown := domain.BackendConformance{
		Backend: "novel_backend", Outcome: domain.ConformancePassed, ProvedAt: admissionEpoch,
	}
	if err := record(unknown); !errors.Is(err, domain.ErrInvalidRunnerBackendClass) {
		t.Errorf("unknown class = %v, want %v", err, domain.ErrInvalidRunnerBackendClass)
	}

	failedWithCaps := domain.BackendConformance{
		Backend:             domain.BackendFreshVMReadOnlyVolumeHandoff,
		Outcome:             domain.ConformanceFailed,
		ConfigurationDigest: "sha256:1111111111111111111111111111111111111111111111111111111111111111",
		Capabilities:        domain.NewCapabilitySnapshot(domain.CapPostExitExport),
		ProvedAt:            admissionEpoch,
	}
	if err := record(failedWithCaps); !errors.Is(err, domain.ErrConformanceCapabilitiesWithoutPass) {
		t.Errorf("failed record with capabilities = %v, want %v",
			err, domain.ErrConformanceCapabilitiesWithoutPass)
	}

	forgedGeneration := conformanceAt(t, domain.ConformancePassed, conformantCapabilities(t), admissionEpoch)
	forgedGeneration.Generation = 41
	if err := record(forgedGeneration); !errors.Is(err, store.ErrConformanceGenerationSupplied) {
		t.Errorf("caller-supplied generation = %v, want %v", err, store.ErrConformanceGenerationSupplied)
	}

	unbound := conformanceAt(t, domain.ConformancePassed, conformantCapabilities(t), admissionEpoch)
	unbound.ConfigurationDigest = domain.UnboundBackendConfigurationDigest
	if err := record(unbound); !errors.Is(err, domain.ErrConformanceConfigurationUnbound) {
		t.Errorf("unbound configuration = %v, want %v",
			err, domain.ErrConformanceConfigurationUnbound)
	}
}

// TestLatestBackendConformanceAbsence pins the Lookup shape: absence is a
// boolean, per backend, never an error.
func TestLatestBackendConformanceAbsence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _ := openUnattendedNoConformance(t)
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		_, found, err := tx.LatestBackendConformance(ctx, domain.DaemonHostID, domain.BackendFreshVMReadOnlyVolumeHandoff)
		if err != nil {
			return err
		}
		if found {
			t.Error("empty log reported a conformance record")
		}
		return nil
	}); err != nil {
		t.Fatalf("LatestBackendConformance: %v", err)
	}
}

// TestRequireHostVerificationConformant gates the executor's declaration
// against its own class's record with the ward mint gate's refusals: no
// record, a failed record, another configuration, and a claim beyond the
// recorded pass each refuse, and a ward pass never stands in for it.
func TestRequireHostVerificationConformant(t *testing.T) {
	t.Parallel()
	const (
		bound = domain.Digest("sha256:1111111111111111111111111111111111111111111111111111111111111111")
		other = domain.Digest("sha256:2222222222222222222222222222222222222222222222222222222222222222")
	)
	declared := domain.NewCapabilitySnapshot(domain.CapCredentialFreeHostVerification)
	hostRecord := func(outcome domain.ConformanceOutcome, caps domain.CapabilitySnapshot, at time.Time) domain.BackendConformance {
		t.Helper()
		record, err := domain.NewBackendConformance(domain.BackendConformanceInput{
			Backend: domain.BackendCredentialFreeHostVerification, Outcome: outcome,
			ConfigurationDigest: bound, Capabilities: caps, ProvedAt: at,
		})
		if err != nil {
			t.Fatalf("NewBackendConformance: %v", err)
		}
		return record
	}
	require := func(s *store.Store, digest domain.Digest, caps domain.CapabilitySnapshot) error {
		return s.Read(context.Background(), func(tx *store.ReadTx) error {
			return tx.RequireHostVerificationConformant(context.Background(), digest, caps)
		})
	}

	s, _ := openUnattendedNoConformance(t)
	if err := require(s, bound, declared); !errors.Is(err, store.ErrBackendNotConformant) {
		t.Fatalf("no record = %v, want ErrBackendNotConformant", err)
	}
	// A ward pass is another class's record and admits nothing here.
	wardCeiling, _ := domain.ProvableCapabilities(domain.BackendFreshVMReadOnlyVolumeHandoff)
	recordConformance(t, s, conformanceAt(t, domain.ConformancePassed, wardCeiling, admissionEpoch))
	if err := require(s, bound, declared); !errors.Is(err, store.ErrBackendNotConformant) {
		t.Fatalf("ward pass only = %v, want ErrBackendNotConformant", err)
	}

	recordConformance(t, s, hostRecord(domain.ConformanceFailed, nil, admissionEpoch))
	if err := require(s, bound, declared); !errors.Is(err, store.ErrBackendNotConformant) {
		t.Fatalf("failed record = %v, want ErrBackendNotConformant", err)
	}

	recordConformance(t, s, hostRecord(domain.ConformancePassed, declared, admissionEpoch.Add(time.Minute)))
	if err := require(s, bound, declared); err != nil {
		t.Fatalf("passed record for the bound digest = %v, want admitted", err)
	}
	if err := require(s, bound, nil); err != nil {
		t.Fatalf("empty declaration under a pass = %v, want admitted (the floor is the engine's)", err)
	}
	if err := require(s, other, declared); !errors.Is(err, domain.ErrAdmissionConfigurationMismatch) {
		t.Fatalf("other digest = %v, want ErrAdmissionConfigurationMismatch", err)
	}
	overclaim := domain.NewCapabilitySnapshot(domain.CapCredentialFreeHostVerification, domain.CapNetworklessExport)
	if err := require(s, bound, overclaim); !errors.Is(err, domain.ErrAdmissionExceedsConformance) {
		t.Fatalf("ward capability claim = %v, want ErrAdmissionExceedsConformance", err)
	}

	// A recheck that begins supersedes the pass; the mint gate holds out the
	// window rather than recovering the superseded proof.
	recordConformance(t, s, hostRecord(domain.ConformanceSuperseded, nil, admissionEpoch.Add(2*time.Minute)))
	if err := require(s, bound, declared); !errors.Is(err, store.ErrBackendNotConformant) {
		t.Fatalf("pending recheck = %v, want ErrBackendNotConformant", err)
	}
}

// TestRequireCollectingConfigurationConformant is #3855's store gate: a run's
// end may be read under the configuration its host runs now only on that
// configuration's own current pass, for the admission's class and host,
// covering the admission's capabilities.
func TestRequireCollectingConfigurationConformant(t *testing.T) {
	t.Parallel()
	full := conformantCapabilities(t)
	pass := func(t *testing.T) domain.BackendConformance {
		return conformanceFor(t, domain.ConformancePassed, full, configurationB, admissionEpoch)
	}
	cases := map[string]struct {
		seed    func(t *testing.T, s *store.Store)
		current domain.Digest
		want    error
	}{
		"its own pass on the admission's host": {
			seed:    func(t *testing.T, s *store.Store) { recordConformance(t, s, pass(t)) },
			current: configurationB,
		},
		"no configuration named": {
			seed: func(t *testing.T, s *store.Store) { recordConformance(t, s, pass(t)) },
			want: domain.ErrAdmissionConfigurationMismatch,
		},
		"no record of its own": {
			seed: func(t *testing.T, s *store.Store) {
				recordConformance(t, s, conformanceAt(t, domain.ConformancePassed, full, admissionEpoch))
			},
			current: configurationB,
			want:    store.ErrBackendNotConformant,
		},
		"a newer failure": {
			seed: func(t *testing.T, s *store.Store) {
				recordConformance(t, s, pass(t))
				recordConformance(t, s, conformanceFor(t, domain.ConformanceFailed, nil, configurationB, admissionEpoch.Add(time.Minute)))
			},
			current: configurationB,
			want:    store.ErrBackendNotConformant,
		},
		"a re-proof under way": {
			seed: func(t *testing.T, s *store.Store) {
				recordConformance(t, s, pass(t))
				recordConformance(t, s, conformanceFor(t, domain.ConformanceSuperseded, nil, configurationB, admissionEpoch.Add(time.Minute)))
			},
			current: configurationB,
			want:    store.ErrBackendNotConformant,
		},
		"a pass short of the admission's capabilities": {
			seed: func(t *testing.T, s *store.Store) {
				recordConformance(t, s, conformanceFor(t, domain.ConformancePassed, full[:1], configurationB, admissionEpoch))
			},
			current: configurationB,
			want:    domain.ErrAdmissionExceedsConformance,
		},
		"another host's pass": {
			seed: func(t *testing.T, s *store.Store) {
				addHostB(t, s)
				recordConformanceOn(t, s, hostB, pass(t))
			},
			current: configurationB,
			want:    store.ErrBackendNotConformant,
		},
		"another class's pass": {
			seed: func(t *testing.T, s *store.Store) {
				record, err := domain.NewBackendConformance(domain.BackendConformanceInput{
					Backend: domain.BackendCordonedHostProcess, Outcome: domain.ConformancePassed,
					ConfigurationDigest: configurationB, Capabilities: domain.CordonedCapabilities(),
					ProvedAt: admissionEpoch,
				})
				if err != nil {
					t.Fatalf("NewBackendConformance: %v", err)
				}
				recordConformance(t, s, record)
			},
			current: configurationB,
			want:    store.ErrBackendNotConformant,
		},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, f := openUnattendedNoConformance(t)
			test.seed(t, s)
			if err := s.Read(t.Context(), func(tx *store.ReadTx) error {
				return tx.RequireCollectingConfigurationConformant(t.Context(), f.admission, test.current)
			}); !errors.Is(err, test.want) {
				t.Fatalf("collect = %v, want %v", err, test.want)
			}
		})
	}
}
