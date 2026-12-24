package engine

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestPassEndsAClosedWorkflowsLeftoverUnlaunchedAttempt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                    string
		inspect                 error
		open, rejected, started bool
	}{
		{name: "never launched", inspect: exec.ErrUnknownInvocation},
		{name: "driver knows it", inspect: nil},
		{name: "driver can't answer", inspect: errors.New("the driver can't answer")},
		{name: "workflow open", inspect: exec.ErrUnknownInvocation, open: true},
		{name: "export rejected", inspect: exec.ErrUnknownInvocation, rejected: true},
		{name: "start recorded", inspect: exec.ErrUnknownInvocation, started: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newInputFilesFixture(t)
			f.composeCordon()
			setUncordoned(f.engine, false, false)
			admission, _, err := f.admitAs(t, domain.RoleImplementer)
			if err != nil {
				t.Fatal(err)
			}
			if admission.Host() != domain.DaemonHostID || admission.AuthIdentityID == nil {
				t.Fatalf("admission on %s with identity %v, want the daemon's host and an identity", admission.Host(), admission.AuthIdentityID)
			}
			id := admission.InvocationID
			if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
				if _, _, err := tx.EnqueueOutbox(t.Context(), string(id), string(domain.AgentInvocationRequestedKind), []byte("{}")); err != nil {
					return err
				}
				if err := tx.MarkOutboxDispatched(t.Context(), string(id)); err != nil || !tc.started {
					return err
				}
				return tx.AppendRunMilestone(t.Context(), domain.RunMilestone{
					RunID: admission.RunID, Kind: domain.MilestoneInvocationStarted,
					InvocationID: &id, RecordedAt: admission.AdmittedAt,
				})
			}); err != nil {
				t.Fatal(err)
			}
			f = f.recordFirstWriter(t, admission)
			f.engine.driver = inspectDriver{f.engine.driver, tc.inspect}
			drainAt := admission.AdmittedAt
			if _, err := newDrain(f.store, drainOldBuild, &drainAt).Request(t.Context()); err != nil {
				t.Fatal(err)
			}
			requireLaunchBlocks(t, f.store, drainAt, id, true)
			if tc.rejected {
				if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
					return tx.RecordExportRejection(t.Context(), domain.ExportRejection{
						InvocationID: id, AdmissionID: admission.ID,
						Findings:      []domain.ExportRejectionFinding{{Kind: "secret", Path: "config.yaml"}},
						TotalFindings: 1, RecordedAt: admission.AdmittedAt,
					})
				}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.open {
				err = f.engine.endClosedUnlaunchedAttempts(t.Context())
			} else {
				closeWorkflowForTest(t, f.store, f.run.ID, false)
				if err := f.engine.reconcileWorkflowClosures(t.Context(), false); err != nil {
					t.Fatal(err)
				}
				requireOutcome(t, f.store, id, false, "")
				err = f.engine.reconcileWorkflowClosures(t.Context(), true)
			}
			if err != nil {
				t.Fatal(err)
			}
			ends := tc.name == "never launched"
			requireOutcome(t, f.store, id, ends, domain.ExecutionOutcomeCanceled)
			requireLaunchBlocks(t, f.store, drainAt, id, !ends)
			if !ends {
				return
			}
			var slots int
			if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
				slots, err = tx.ActiveUsagePoolSlotCount(t.Context(), domain.AuthIdentity{ID: *admission.AuthIdentityID}.EffectiveUsagePool())
				return err
			}); err != nil || slots != 0 {
				t.Fatalf("usage pool slots = %d, %v; want 0", slots, err)
			}
		})
	}
}

func requireLaunchBlocks(t *testing.T, st *store.Store, now time.Time, id domain.InvocationID, want bool) {
	t.Helper()
	var report store.RestartReadinessReport
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		report, err = tx.RestartReadinessReport(t.Context(), now, nil, domain.KeepCordonedNone, false)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	blocks := slices.Contains(report.Details, store.InvocationBlocker(domain.RestartBlockerExecutionLaunch, id))
	if blocks != want || report.Readiness.Drain == nil {
		t.Fatalf("readiness under the drain = %+v; want launch %s blocking: %t", report, id, want)
	}
}
