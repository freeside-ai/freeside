package store

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestCordonedCheckOffersDifferOnlyInTheirHostAndDigest(t *testing.T) {
	t.Parallel()
	ended := cordonedCapAt.Add(time.Hour)
	for name, tc := range map[string]struct {
		mutate func(*domain.CordonedCheckAdmission)
		want   error
	}{
		"an end":             {func(a *domain.CordonedCheckAdmission) { a.EndedAt = &ended }, domain.ErrInvalidCordonedCheck},
		"another invocation": {func(a *domain.CordonedCheckAdmission) { a.InvocationID = "verify-other" }, ErrInvalidAdmissionOffers},
		"another run":        {func(a *domain.CordonedCheckAdmission) { a.RunID = capacityRun("2-b") }, ErrInvalidAdmissionOffers},
		"another class": {func(a *domain.CordonedCheckAdmission) {
			a.IsolationClass = domain.BackendUncordonedSimulatorHostProcess
		}, ErrInvalidAdmissionOffers},
		"another mode":          {func(a *domain.CordonedCheckAdmission) { a.OperatingMode = domain.ModeUnattended }, ErrInvalidAdmissionOffers},
		"another command count": {func(a *domain.CordonedCheckAdmission) { a.Commands = 3 }, ErrInvalidAdmissionOffers},
		"a second place":        {func(a *domain.CordonedCheckAdmission) { a.Places = 2 }, ErrInvalidAdmissionOffers},
		"another admission time": {func(a *domain.CordonedCheckAdmission) {
			a.AdmittedAt = cordonedCapAt.Add(time.Minute)
		}, ErrInvalidAdmissionOffers},
		"the first offer's host": {func(a *domain.CordonedCheckAdmission) { a.ExecutionHostID = domain.DaemonHostID }, ErrInvalidAdmissionOffers},
	} {
		second := checkAdmission("1-a", "attic")
		second.BackendConfigurationDigest = domain.Digest("sha256:ab" + strings.Repeat("0", 62))
		tc.mutate(&second)
		offers := CordonedCheckOffers{Offers: []CordonedCheckOffer{
			{Admission: checkAdmission("1-a", domain.DaemonHostID)}, {Admission: second},
		}}
		if err := offers.validate(); !errors.Is(err, tc.want) {
			t.Errorf("%s: validate = %v, want %v", name, err, tc.want)
		}
	}
	second := checkAdmission("1-a", "attic")
	second.BackendConfigurationDigest = domain.Digest("sha256:ab" + strings.Repeat("0", 62))
	offers := CordonedCheckOffers{Offers: []CordonedCheckOffer{
		{Admission: checkAdmission("1-a", domain.DaemonHostID)}, {Admission: second},
	}}
	if err := offers.validate(); err != nil {
		t.Fatalf("offers on two hosts under two digests: validate = %v", err)
	}
	invalid := checkAdmission("1-a", domain.DaemonHostID)
	invalid.OperatingMode = "sometimes"
	if err := (CordonedCheckOffers{Offers: []CordonedCheckOffer{{Admission: invalid}}}).validate(); err == nil {
		t.Fatal("an offer under an unknown mode validated")
	}
}

func TestAdmitCheckOffersEndsTheVerificationsLaunchWait(t *testing.T) {
	t.Parallel()
	st := cordonedCapStore(t, "1-a")
	admission := checkAdmission("1-a", domain.DaemonHostID)
	if err := st.Write(t.Context(), func(tx *WriteTx) error {
		return tx.RecordLaunchWait(t.Context(), admission.InvocationID, admission.RunID,
			LaunchWaitCordonedLaunch, cordonedCapAt)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := admitCheck(t, st, admission); err != nil {
		t.Fatal(err)
	}
	var waits int
	if err := st.db.QueryRowContext(t.Context(),
		`SELECT count(*) FROM launch_waits WHERE invocation_id = ?`, admission.InvocationID).Scan(&waits); err != nil {
		t.Fatal(err)
	}
	if waits != 0 {
		t.Fatalf("%d launch waits left after the grant, want none", waits)
	}
}

func TestEndCordonedCheckKeepsTheFirstEnd(t *testing.T) {
	t.Parallel()
	st := cordonedCapStore(t, "1-a")
	if _, err := admitCheck(t, st, checkAdmission("1-a", domain.DaemonHostID)); err != nil {
		t.Fatal(err)
	}
	first, later := cordonedCapAt.Add(time.Hour), cordonedCapAt.Add(2*time.Hour)
	for _, at := range []time.Time{first, later} {
		if err := st.Write(t.Context(), func(tx *WriteTx) error {
			return tx.EndCordonedCheck(t.Context(), "verify-1-a", at)
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Read(t.Context(), func(tx *ReadTx) error {
		stored, _, err := tx.CordonedCheckAdmission(t.Context(), "verify-1-a")
		if err != nil {
			return err
		}
		if stored.EndedAt == nil || !stored.EndedAt.Equal(first) {
			t.Errorf("ended at %v, want the first end %v", stored.EndedAt, first)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCordonedCheckReadsFailOnAStoredRowThatFailsValidation(t *testing.T) {
	t.Parallel()
	st := cordonedCapStore(t, "1-a")
	if _, err := admitCheck(t, st, checkAdmission("1-a", domain.DaemonHostID)); err != nil {
		t.Fatal(err)
	}
	if err := st.Write(t.Context(), func(tx *WriteTx) error {
		return tx.RecordVerificationCommands(t.Context(), []domain.VerificationCommand{
			{InvocationID: "verify-1-a", RunID: capacityRun("1-a"), Ordinal: 0, Room: "project_image", IsolationClass: new(domain.BackendCordonedHostProcess), ExecutionHostID: new(domain.DaemonHostID)},
		})
	}); err != nil {
		t.Fatal(err)
	}
	execAll(t, t.Context(), st.db,
		`UPDATE cordoned_check_admissions SET operating_mode = 'sometimes'`,
		`UPDATE verification_commands SET isolation_class = 'cordon_of_one'`,
	)
	if err := st.Read(t.Context(), func(tx *ReadTx) error {
		if _, _, err := tx.CordonedCheckAdmission(t.Context(), "verify-1-a"); err == nil {
			t.Error("an admission with an unknown mode was read")
		}
		if _, err := tx.ListRunVerificationCommands(t.Context(), capacityRun("1-a")); err == nil {
			t.Error("a command under an unknown class was read")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
