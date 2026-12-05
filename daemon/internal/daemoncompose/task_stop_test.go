package daemoncompose

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

// stopDriver answers a Stop's cancellation and never-launched proof as
// scripted, and counts the proofs asked for.
type stopDriver struct {
	cancelErr, proofErr error
	proofs              int
}

func (d *stopDriver) CancelAndConfirm(context.Context, domain.InvocationID) error {
	return d.cancelErr
}

func (d *stopDriver) ProveNeverLaunched(context.Context, domain.InvocationID) error {
	d.proofs++
	return d.proofErr
}

const stopTestInvocation = domain.InvocationID("inv-implement-stop-run")

// stopStore is a store holding stopTestInvocation's admission under the
// warded class when admitted is set, and nothing of it otherwise.
func stopStore(t *testing.T, admitted bool) *store.Store {
	t.Helper()
	return stopStoreAt(t, filepath.Join(t.TempDir(), "store.db"), domain.CapabilitySnapshot{}, admitted)
}

func stopStoreAt(t *testing.T, path string, floor domain.CapabilitySnapshot, admitted bool) *store.Store {
	t.Helper()
	st := storetest.Open(t, path, store.Options{
		AdmissionFloors: map[domain.OperatingMode]domain.CapabilitySnapshot{domain.ModeAttendedDev: floor},
	})
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	if !admitted {
		return st
	}
	const runID, stageID, attemptID = domain.RunID("stop-run"), domain.StageID("implement-stop-run"), domain.AttemptID("attempt-stop-run")
	seedCaptureRun(t, st, runID)
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		run, err := tx.GetRun(t.Context(), runID)
		if err != nil {
			return err
		}
		run.Stages = []domain.Stage{{
			ID: stageID, RunID: runID, Name: "implementation",
			Attempts: []domain.Attempt{{
				ID: attemptID, StageID: stageID, Number: 1, InvocationID: stopTestInvocation,
			}},
		}}
		if err := tx.PutRun(t.Context(), run); err != nil {
			return err
		}
		admission, err := domain.NewExecutionAdmission(domain.ExecutionAdmissionInput{
			InvocationID: stopTestInvocation, RunID: runID, StageID: stageID, AttemptID: attemptID,
			Backend:       string(domain.BackendFreshVMReadOnlyVolumeHandoff),
			Capabilities:  domain.NewCapabilitySnapshot(domain.CapPostExitExport),
			OperatingMode: domain.ModeAttendedDev, CredentialMode: domain.CredentialSubscriptionContained,
			EgressProfile: domain.EgressCleanVerification,
			ImageRef:      domain.ImageRef("ghcr.io/freeside-ai/agent@sha256:" + strings.Repeat("ab", 32)),
			SpecDigest:    run.SpecDigest, PolicyDigest: run.PolicyDigest, InputDigest: "sha256:stop-input",
			Base: domain.BaseRevision{
				Repo: "owner/repo", RepositoryID: 424242, BaseRef: "main", BaseSHA: "deadbeef",
			},
			Workspace: "stop-workspace", AdmittedAt: activeResourceTestTime,
		})
		if err != nil {
			return err
		}
		return tx.RecordExecutionAdmission(t.Context(), admission)
	}); err != nil {
		t.Fatal(err)
	}
	return st
}

// TestStopStageAttempt: only an invocation the driver doesn't know, admitted
// under the warded class, is confirmed by the never-launched proof. The
// driver's other answers stand, and what the store can't answer is an error.
func TestStopStageAttempt(t *testing.T) {
	t.Parallel()
	unknown := errors.Join(errors.New("test driver"), exec.ErrUnknownInvocation)
	refused := errors.New("the ward holds a container of it")
	for name, test := range map[string]struct {
		driver   stopDriver
		admitted bool
		closed   bool
		reason   string
		err      error
		proofs   int
	}{
		"driver confirms":   {admitted: true},
		"driver refuses":    {driver: stopDriver{cancelErr: refused}, admitted: true, err: refused},
		"proven":            {driver: stopDriver{cancelErr: unknown}, admitted: true, proofs: 1},
		"proof refuses":     {driver: stopDriver{cancelErr: unknown, proofErr: refused}, admitted: true, err: refused, proofs: 1},
		"no admission":      {driver: stopDriver{cancelErr: unknown}, reason: "no admission record"},
		"unreadable record": {driver: stopDriver{cancelErr: unknown}, admitted: true, closed: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := stopStore(t, test.admitted)
			if test.closed {
				if err := st.Close(); err != nil {
					t.Fatal(err)
				}
			}
			driver := test.driver
			reason, err := stopStageAttempt(t.Context(), st, &driver, stopTestInvocation)
			if test.closed && (reason != "" || err == nil) {
				t.Fatalf("stop on an unreadable record = %q, %v; want an error and no reason", reason, err)
			}
			if !test.closed && !errors.Is(err, test.err) || (reason == "") != (test.reason == "") || !strings.Contains(reason, test.reason) {
				t.Fatalf("stop = %q, %v; want reason %q, error %v", reason, err, test.reason, test.err)
			}
			if driver.proofs != test.proofs {
				t.Fatalf("never-launched proofs = %d, want %d", driver.proofs, test.proofs)
			}
		})
	}
}

func TestStopStageAttemptReadsTheRecordWithoutCurrentPolicy(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "store.db")
	if err := stopStoreAt(t, path, domain.CapabilitySnapshot{}, true).Close(); err != nil {
		t.Fatal(err)
	}
	st := stopStoreAt(t, path, domain.NewCapabilitySnapshot(domain.CapReadOnlyRemount), false)
	driver := &stopDriver{cancelErr: exec.ErrUnknownInvocation}
	reason, err := stopStageAttempt(t.Context(), st, driver, stopTestInvocation)
	if err != nil || reason != "" || driver.proofs != 1 {
		t.Fatalf("stop under a raised floor = %q, %v after %d proofs; want the never-launched proof", reason, err, driver.proofs)
	}
}

// TestOnlyTheWardedClassHasANeverLaunchedProof: every other class, known or
// not, settles the Stop without asking the ward about it.
func TestOnlyTheWardedClassHasANeverLaunchedProof(t *testing.T) {
	t.Parallel()
	for _, class := range append([]domain.RunnerBackendClass{"", "unregistered_class"}, domain.AllRunnerBackendClasses...) {
		driver := &stopDriver{}
		reason, err := proveUnlaunchedAttempt(t.Context(), driver, stopTestInvocation, class)
		if err != nil {
			t.Fatalf("class %q: %v", class, err)
		}
		warded := class == domain.BackendFreshVMReadOnlyVolumeHandoff
		if (reason == "") != warded || (driver.proofs == 1) != warded {
			t.Errorf("class %q: reason %q after %d proofs, want a proof %t", class, reason, driver.proofs, warded)
		}
	}
}
