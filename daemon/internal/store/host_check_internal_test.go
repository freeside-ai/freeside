package store

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func hostCheckAdmission(name string, host domain.ExecutionHostID) domain.CordonedCheckAdmission {
	admission := checkAdmission(name, host)
	admission.RunID = ""
	return admission
}

func TestHostCheckWaitsBehindEveryWaitingLaunch(t *testing.T) {
	t.Parallel()
	st := cordonedCapStore(t, "1-a")
	addCapHost(t, st, "mini")
	recordCordonedWait(t, st, "1-a")

	check := hostCheckAdmission("host", "mini")
	_, err := admitCheck(t, st, check)
	wantCordonedCapRefusal(t, err, "a host check beside one waiting writer", domain.CordonedLaunchHold{
		Hosts: []domain.CordonedLaunchHost{{HostID: "mini", Conditions: []domain.ExecutionHostCondition{}}},
		Ahead: 1,
	})
	if err := admitCordonedCap(t, st, cordonedCapAdmission(t, "1-a", domain.BackendCordonedHostProcess)); err != nil {
		t.Fatalf("the waiting writer after the host check was refused: %v", err)
	}
	if got, err := admitCheck(t, st, check); err != nil || !reflect.DeepEqual(got, check) {
		t.Fatalf("the host check once nothing waits = %+v, %v; want %+v", got, err, check)
	}
}

func TestHostCheckTakesNoPlaceOverTheHostCount(t *testing.T) {
	t.Parallel()
	st := cordonedCapStore(t, "1-a")
	addCapHost(t, st, "mini")
	setCapHostCount(t, st, domain.DaemonHostID, 1)
	if err := admitCordonedCap(t, st, cordonedCapAdmission(t, "1-a", domain.BackendCordonedHostProcess)); err != nil {
		t.Fatal(err)
	}
	_, err := admitCheck(t, st, hostCheckAdmission("host", domain.DaemonHostID))
	wantCordonedCapRefusal(t, err, "a host check on a full host beside an open one", fullDaemonHost(1, 1))

	exportCordonedLaunch(t, st, "1-a")
	setCapHostCondition(t, st, domain.DaemonHostID, domain.ExecutionHostMemoryPressure)
	_, err = admitCheck(t, st, hostCheckAdmission("host", domain.DaemonHostID))
	wantCordonedCapRefusal(t, err, "a host check on a pressured host", domain.CordonedLaunchHold{
		Hosts: []domain.CordonedLaunchHost{closedHost(domain.DaemonHostID, domain.ExecutionHostMemoryPressure)},
	})

	unproved := hostCheckAdmission("host", "mini")
	unproved.OperatingMode = domain.ModeUnattended
	if _, err := admitCheck(t, st, unproved); !ConformanceRefusal(err) {
		t.Fatalf("an unattended host check with no proof = %v, want the proof's refusal", err)
	}
}

func TestAnOpenHostCheckHoldsItsHost(t *testing.T) {
	t.Parallel()
	st := cordonedCapStore(t, "1-a")
	addCapHost(t, st, "mini")
	setCapHostCount(t, st, domain.DaemonHostID, 1)
	for name, host := range map[string]domain.ExecutionHostID{"on-daemon": domain.DaemonHostID, "on-mini": "mini"} {
		if _, err := admitCheck(t, st, hostCheckAdmission(name, host)); err != nil {
			t.Fatal(err)
		}
	}
	err := admitCordonedCap(t, st, cordonedCapAdmission(t, "1-a", domain.BackendCordonedHostProcess))
	if !errors.Is(err, domain.ErrCordonedLaunchCap) {
		t.Fatalf("a writer beside an open host check = %v, want ErrCordonedLaunchCap", err)
	}
	remove := func() error {
		return st.Write(t.Context(), func(tx *WriteTx) error { return tx.RemoveExecutionHost(t.Context(), "mini", time.Now()) })
	}
	if err := remove(); !errors.Is(err, ErrExecutionHostHoldsLaunch) {
		t.Fatalf("remove a host with an open host check = %v, want ErrExecutionHostHoldsLaunch", err)
	}
	endCheck(t, st, "on-mini")
	endCheck(t, st, "on-daemon")
	if err := remove(); err != nil {
		t.Fatalf("remove the host once its check ended: %v", err)
	}
}
