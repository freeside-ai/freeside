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

func executionRulesRaisedFloor() store.Options {
	return store.Options{AdmissionFloors: map[domain.OperatingMode]domain.CapabilitySnapshot{
		domain.ModeAttendedDev: domain.NewCapabilitySnapshot(domain.CapNetworklessExport),
	}}
}

func executionRulesReopen(t *testing.T, s *store.Store, path string, opts store.Options) *store.Store {
	t.Helper()
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	return storetest.Open(t, path, opts)
}

func executionRulesTwoAttemptStore(
	t *testing.T, path string,
) (*store.Store, admissionFixture, domain.ExecutionAdmission) {
	t.Helper()
	ctx := context.Background()
	first := newAdmissionFixture(t, func(in *domain.ExecutionAdmissionInput) {
		in.AdmittedAt = admissionEpoch.Add(100 * time.Millisecond)
	})
	secondIdentity := first.identity
	secondIdentity.ID = "auth-2"
	second := newAdmissionFixture(t, func(in *domain.ExecutionAdmissionInput) {
		in.InvocationID, in.AttemptID = "inv-2", "attempt-2"
		in.AuthIdentityID = &secondIdentity.ID
		in.AdmittedAt = admissionEpoch.Add(150 * time.Millisecond)
	}).admission
	first.run.Stages[0].Attempts = append(first.run.Stages[0].Attempts, domain.Attempt{
		ID: "attempt-2", StageID: "stage-1", Number: 2, InvocationID: "inv-2",
	})
	s := openWithFixtureAt(t, path, first, store.Options{AdmissionFloors: attendedFloors()})
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordAuthIdentity(ctx, secondIdentity, admissionEpoch)
	}); err != nil {
		t.Fatalf("record second identity: %v", err)
	}
	for _, admission := range []domain.ExecutionAdmission{first.admission, second} {
		if err := recordAdmission(t, s, admission); err != nil {
			t.Fatalf("record %s: %v", admission.InvocationID, err)
		}
	}
	return s, first, second
}

func TestRunAdmissionsListInInsertionOrderWhenSubsecondInstantsMisorderAsText(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, f, _ := executionRulesTwoAttemptStore(t, tempDBPath(t))
	var got []domain.ExecutionAdmission
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		got, err = tx.ListRunExecutionAdmissions(ctx, f.run.ID)
		return err
	}); err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(got) != 2 || got[0].InvocationID != "inv-1" || got[1].InvocationID != "inv-2" {
		t.Fatalf("admissions = %v, want inv-1 then inv-2", got)
	}
}

func TestOpenRunExecutionAttemptsDropsEndedAttemptsWithoutRegatingAdmissions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := tempDBPath(t)
	s, f, _ := executionRulesTwoAttemptStore(t, path)
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordExecutionOutcome(ctx, domain.ExecutionOutcome{
			InvocationID: "inv-1", AdmissionID: f.admission.ID,
			Status: domain.ExecutionOutcomeLost, RecordedAt: admissionEpoch.Add(time.Hour),
		})
	}); err != nil {
		t.Fatalf("record outcome: %v", err)
	}
	raised := executionRulesReopen(t, s, path, executionRulesRaisedFloor())
	var open []store.ExecutionAttempt
	if err := raised.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		open, err = tx.OpenRunExecutionAttempts(ctx, f.run.ID)
		return err
	}); err != nil {
		t.Fatalf("open attempts under a raised floor: %v", err)
	}
	if len(open) != 1 || open[0].InvocationID != "inv-2" {
		t.Fatalf("open attempts = %v, want only inv-2", open)
	}
}

func TestExecutionHistoryStaysRecordableUnderARaisedFloor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newAdmissionFixture(t, nil)
	path := tempDBPath(t)
	s := openWithFixtureAt(t, path, f, store.Options{AdmissionFloors: attendedFloors()})
	if err := recordAdmission(t, s, f.admission); err != nil {
		t.Fatalf("record admission: %v", err)
	}
	raised := executionRulesReopen(t, s, path, executionRulesRaisedFloor())

	export, err := domain.NewExecutionExport(domain.ExecutionExportInput{
		InvocationID: "inv-1", AdmissionID: f.admission.ID,
		ObservedBaseSHA: f.admission.Base.BaseSHA, HeadSHA: "cafebabe",
		ManifestDigest: "sha256:manifest", RecordedAt: admissionEpoch.Add(time.Minute),
	})
	if err != nil {
		t.Fatalf("NewExecutionExport: %v", err)
	}
	if err := raised.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordExecutionExportRecord(ctx, export)
	}); err != nil {
		t.Fatalf("record export history under a raised floor: %v", err)
	}
	if err := raised.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordCurrentImportStart(ctx, domain.CurrentImportStart{
			InvocationID: "inv-1", AdmissionID: f.admission.ID,
		})
	}); err != nil {
		t.Fatalf("record import start under a raised floor: %v", err)
	}
	rejection, err := domain.NewExportRejection(domain.ExportRejectionInput{
		InvocationID: "inv-1", AdmissionID: f.admission.ID,
		Findings:      []domain.ExportRejectionFinding{{Kind: "allowlist_violation", Path: "dist/bundle.js"}},
		TotalFindings: 1, RecordedAt: admissionEpoch.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("NewExportRejection: %v", err)
	}
	if err := raised.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordExportRejection(ctx, rejection)
	}); err != nil {
		t.Fatalf("record rejection under a raised floor: %v", err)
	}
	if err := raised.Read(ctx, func(tx *store.ReadTx) error {
		if _, err := tx.GetExportRejection(ctx, "inv-1"); err != nil {
			return err
		}
		records, err := tx.ListRunExecutionAdmissionRecords(ctx, f.run.ID)
		if err != nil {
			return err
		}
		if len(records) != 1 || records[0].ID != f.admission.ID {
			t.Errorf("admission records = %v, want the one recorded admission", records)
		}
		return nil
	}); err != nil {
		t.Fatalf("read history under a raised floor: %v", err)
	}
}

func TestExecutionOutcomeReadReappliesCurrentPolicy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newAdmissionFixture(t, nil)
	path := tempDBPath(t)
	s := openWithFixtureAt(t, path, f, store.Options{AdmissionFloors: attendedFloors()})
	if err := recordAdmission(t, s, f.admission); err != nil {
		t.Fatalf("record admission: %v", err)
	}
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordExecutionOutcome(ctx, domain.ExecutionOutcome{
			InvocationID: "inv-1", AdmissionID: f.admission.ID,
			Status: domain.ExecutionOutcomeLost, RecordedAt: admissionEpoch.Add(time.Hour),
		})
	}); err != nil {
		t.Fatalf("record outcome: %v", err)
	}
	raised := executionRulesReopen(t, s, path, executionRulesRaisedFloor())
	err := raised.Read(ctx, func(tx *store.ReadTx) error {
		_, err := tx.GetExecutionOutcome(ctx, "inv-1")
		return err
	})
	if !errors.Is(err, domain.ErrCapabilityBelowFloor) {
		t.Fatalf("outcome read under a raised floor = %v, want %v", err, domain.ErrCapabilityBelowFloor)
	}
}

func TestSupersedeRefusesAnAttemptWithAnExportRejection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newSupersedeFixture(t, nil, nil, true)
	rejection, err := domain.NewExportRejection(domain.ExportRejectionInput{
		InvocationID: f.stale.InvocationID, AdmissionID: f.stale.ID,
		Findings:      []domain.ExportRejectionFinding{{Kind: "allowlist_violation", Path: "dist/bundle.js"}},
		TotalFindings: 1, RecordedAt: admissionEpoch.Add(time.Minute),
	})
	if err != nil {
		t.Fatalf("NewExportRejection: %v", err)
	}
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordExportRejection(ctx, rejection)
	}); err != nil {
		t.Fatalf("record rejection: %v", err)
	}
	if err := f.supersede(t); !errors.Is(err, store.ErrAdmissionNotSupersedable) {
		t.Fatalf("supersede = %v, want %v", err, store.ErrAdmissionNotSupersedable)
	}
	f.requireAdmissions(t, f.stale)
}

func TestSupersededExecutionAdmissionsListOldestFirst(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newSupersedeFixture(t, nil, nil, true)
	if err := f.supersede(t); err != nil {
		t.Fatalf("first supersede: %v", err)
	}
	third := domain.Digest("sha256:3333333333333333333333333333333333333333333333333333333333333333")
	seedConformanceFor(t, f.store, third)
	profile := testTrustProfile(t, "owner/repo", 424242)
	latest := newAdmissionFixture(t, func(in *domain.ExecutionAdmissionInput) {
		in.OperatingMode = domain.ModeUnattended
		in.Capabilities = conformantCapabilities(t)
		in.TrustProfileDigest = &profile.ProfileDigest
		in.BackendConfigurationDigest = third
		in.AdmittedAt = admissionEpoch.Add(2 * time.Hour)
	}).admission
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		_, err := tx.SupersedeUnstartedExecutionAdmission(ctx, f.fresh, store.OfferAdmission(latest), nil)
		return err
	}); err != nil {
		t.Fatalf("second supersede: %v", err)
	}
	f.requireAdmissions(t, latest, f.stale, f.fresh)
}
