package ward

import (
	"context"
	"errors"
	"io"
	"os"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type recoverClaimsJournal struct {
	HandoffJournal
	closeCtxErr error
	closed      bool
}

func (j *recoverClaimsJournal) Close(ctx context.Context, runID string, outcome HandoffJournalOutcome) error {
	j.closed = true
	j.closeCtxErr = ctx.Err()
	return j.HandoffJournal.Close(ctx, runID, outcome)
}

func recoverClaimsFailedWriter(t *testing.T, fx *recoveryFixture) HandoffSpec {
	t.Helper()
	hs := testHandoffSpec()
	hs.Agent.OutcomeMarkerPath = fx.cfg.WorkspaceTarget + "/.freeside/evidence/writer-outcome"
	hs.Agent.Command = []string{"sh", "-c", "run; echo " + WriterNoncePlaceholder}
	fx.openRecord(t, hs)
	names := namesFor(hs.RunID)
	labels := fx.runLabels(hs.RunID)
	fx.worldVolume(t, names.Workspace, labels)
	fx.worldContainer(t, ContainerSpec{
		Size: testContainerSize,
		Name: names.Agent, Image: hs.Agent.Image, Command: hs.Agent.Command, Labels: labels,
	}, false)
	fx.rt.writerStatus = 9
	return hs
}

func recoverClaimsReadHeld(t *testing.T, fx *recoveryFixture, recordedHolder domain.InvocationID) (HandoffSpec, domain.AuthStoreReadHold) {
	t.Helper()
	hs := testReadHeldHandoffSpec("run-read-claims", "inv-a")
	opened := time.Date(2026, 7, 1, 11, 0, 0, 0, time.UTC)
	recorded := domain.AuthStoreReadHold{
		AuthIdentityID: "identity-fixture", Holder: recordedHolder, AcquiredAt: opened, ExpiresAt: opened.Add(100 * time.Hour),
	}
	fx.putReadHeldRecord(t, hs, recorded)
	if _, err := fx.l.grantRead("identity-fixture", recordedHolder, opened, recorded.ExpiresAt); err != nil {
		t.Fatal(err)
	}
	return hs, recorded
}

func TestRecoverCancellationOutranksARecoveredNonzeroWriterStatus(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := recoverClaimsFailedWriter(t, fx)
	if err := fx.j.MarkCancellationRequested(context.Background(), hs.RunID); err != nil {
		t.Fatal(err)
	}

	res, err := fx.recover(t, hs.RunID, hs)
	if err != nil {
		t.Fatalf("Recover = %v, want committed cancellation", err)
	}
	if res.Outcome != RecoveryCanceled {
		t.Fatalf("Outcome = %q, want canceled over the writer's status 9", res.Outcome)
	}
	fx.wantClosed(t, hs.RunID, HandoffCanceled)
	fx.assertReaped(t)
}

func TestRecoverMakesTheExportLocatableBeforeItClosesCompleted(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testHandoffSpec()
	fx.openRecord(t, hs)
	if err := fx.j.MarkWriterComplete(context.Background(), hs.RunID); err != nil {
		t.Fatal(err)
	}
	fx.worldVolume(t, namesFor(hs.RunID).Workspace, fx.runLabels(hs.RunID))

	res, err := fx.recover(t, hs.RunID, hs)
	if err != nil || res.Outcome != RecoveryExported {
		t.Fatalf("Recover = %+v, %v, want adoption", res, err)
	}
	located := fx.rt.callIndex("journal-export-materialized " + hs.RunID)
	closed := fx.rt.callIndex("journal-close " + hs.RunID + " " + string(HandoffCompleted))
	if located == -1 || closed == -1 || located > closed {
		t.Fatalf("export located at call %d, closed at %d: want the location durable first", located, closed)
	}
}

func TestRecoverReleasesNoLeaseWhoseStoredWindowDiffersInOneField(t *testing.T) {
	t.Parallel()
	for name, alter := range map[string]func(*domain.AuthStoreMutationLease){
		"holder":   func(l *domain.AuthStoreMutationLease) { l.Holder = "inv-other" },
		"acquired": func(l *domain.AuthStoreMutationLease) { l.AcquiredAt = l.AcquiredAt.Add(time.Minute) },
		"expires":  func(l *domain.AuthStoreMutationLease) { l.ExpiresAt = l.ExpiresAt.Add(time.Minute) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fx := newRecoveryFixture(t)
			hs := testLeasedHandoffSpec()
			rec := fx.openRecord(t, hs)
			stored := domain.AuthStoreMutationLease{
				AuthIdentityID: rec.Lease.AuthIdentityID, Holder: rec.Lease.Holder, Fence: rec.Lease.Fence,
				AcquiredAt: rec.Lease.AcquiredAt, ExpiresAt: rec.Lease.ExpiresAt,
			}
			alter(&stored)
			fx.l.lease = stored

			res, err := fx.recover(t, hs.RunID, hs)
			if err != nil || res.Outcome != RecoveryLoss {
				t.Fatalf("Recover = %+v, %v, want committed loss", res, err)
			}
			if fx.l.released || fx.rt.callIndex("lease-release "+string(rec.Lease.AuthIdentityID)) != -1 {
				t.Fatal("recovery released a window that is not the one its record names")
			}
		})
	}
}

func TestRecoverFailsClosedWhenTheRecordedReadHoldCannotBeRead(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs, _ := recoverClaimsReadHeld(t, fx, "inv-a")
	fx.l.onGetRead = func(domain.AuthStoreReadHold) (domain.AuthStoreReadHold, error) {
		return domain.AuthStoreReadHold{}, errors.New("fixture: store unavailable")
	}

	if _, err := fx.recover(t, hs.RunID, hs); err == nil {
		t.Fatal("Recover = nil, want the unreadable hold to fail closed")
	}
	if fx.rt.callIndex("read-release identity-fixture") != -1 {
		t.Fatal("recovery released a hold it could not read")
	}
	if rec := fx.j.snapshot(hs.RunID); rec == nil || rec.Outcome != nil {
		t.Fatalf("journal record = %+v, want it left open for a retry", rec)
	}
}

func TestRecoverRefusesARecordWhoseReadHoldNamesAnotherHolderThanTheSpec(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs, _ := recoverClaimsReadHeld(t, fx, "inv-other")

	_, err := fx.recover(t, hs.RunID, hs)
	if !errors.Is(err, ErrInvalidJournalRecord) {
		t.Fatalf("Recover = %v, want ErrInvalidJournalRecord", err)
	}
	if fx.l.liveReadHolds() == 0 {
		t.Fatal("recovery released the hold another holder's record named")
	}
}

func TestRecoverRemovesItsHostScratchWhenItErrorsRetryably(t *testing.T) {
	fx := newRecoveryFixture(t)
	scratch := t.TempDir()
	t.Setenv("TMPDIR", scratch)
	hs := testHandoffSpec()
	fx.openRecord(t, hs)
	names := namesFor(hs.RunID)
	if err := fx.j.MarkWriterComplete(context.Background(), hs.RunID); err != nil {
		t.Fatal(err)
	}
	fx.worldVolume(t, names.Workspace, fx.runLabels(hs.RunID))
	exported := false
	fx.rt.onExport = func(id string, _ io.Writer) error {
		if id == names.Exporter {
			exported = true
			return errors.New("fixture: transient export failure")
		}
		return nil
	}

	if _, err := fx.recover(t, hs.RunID, hs); err == nil {
		t.Fatal("Recover succeeded despite the export failure")
	}
	if !exported {
		t.Fatal("recovery failed before it exported, so it made no scratch to remove")
	}
	fx.wantOpen(t, hs.RunID)
	for _, dir := range []string{scratch, fx.cfg.ExportRoot} {
		left, err := os.ReadDir(dir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if len(left) != 0 {
			t.Errorf("a retryable failure left %d entries in %s, the first %q", len(left), dir, left[0].Name())
		}
	}
}

func TestRecoverCommitsItsCloseAfterTheCallerCancelsDuringTeardown(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testHandoffSpec()
	fx.openRecord(t, hs)
	fx.worldVolume(t, namesFor(hs.RunID).Workspace, fx.runLabels(hs.RunID))
	journal := &recoverClaimsJournal{HandoffJournal: fx.cfg.Journal}
	fx.cfg.Journal = journal
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fx.rt.onListContainers = func(list []ContainerSummary) ([]ContainerSummary, error) {
		cancel()
		return list, nil
	}

	res, err := fx.backend(t).Recover(ctx, hs.RunID, hs)
	if err != nil || res.Outcome != RecoveryLoss {
		t.Fatalf("Recover = %+v, %v, want committed loss", res, err)
	}
	if !journal.closed || journal.closeCtxErr != nil {
		t.Fatalf("close ran %t with context error %v, want it detached from the caller", journal.closed, journal.closeCtxErr)
	}
	fx.wantClosed(t, hs.RunID, HandoffLoss)
}

func TestRecoveryAuditInspectsAContainerWhoseListingOmitsItsLabels(t *testing.T) {
	t.Parallel()
	token := Label{Key: ownershipLabelKey, Value: testRecoveryToken}
	for name, tc := range map[string]struct {
		inspectObserves bool
		wantErr         bool
	}{
		"inspect proves it is not the run's": {inspectObserves: true, wantErr: false},
		"inspect cannot observe its labels":  {inspectObserves: false, wantErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fx := newRecoveryFixture(t)
			fx.worldContainer(t, ContainerSpec{
				Size: testContainerSize, Name: "freeside-other", Image: "img", Labels: runLabels("run-other"),
			}, false)
			fx.rt.onListContainers = func(list []ContainerSummary) ([]ContainerSummary, error) {
				for i := range list {
					list[i].LabelsObserved = false
				}
				return list, nil
			}
			fx.rt.onInspect = func(_ string, rep InspectReport) (InspectReport, error) {
				rep.LabelsObserved = tc.inspectObserves
				return rep, nil
			}
			err := fx.backend(t).auditRunAbsent(context.Background(), token)
			if (err != nil) != tc.wantErr {
				t.Fatalf("audit = %v, want error %t", err, tc.wantErr)
			}
		})
	}
}

func TestRecoverNamesTheRefusedCheckOnlyForALossARefusedAdoptionForced(t *testing.T) {
	t.Parallel()
	refused := newRecoveryFixture(t)
	refused.cfg.Scanner = scannerFunc(func(context.Context, string) error {
		return errors.New("fixture: refuse every export")
	})
	hs := testHandoffSpec()
	refused.openRecord(t, hs)
	if err := refused.j.MarkWriterComplete(context.Background(), hs.RunID); err != nil {
		t.Fatal(err)
	}
	refused.worldVolume(t, namesFor(hs.RunID).Workspace, refused.runLabels(hs.RunID))
	res, err := refused.recover(t, hs.RunID, hs)
	if err != nil || res.Outcome != RecoveryLoss {
		t.Fatalf("Recover = %+v, %v, want committed loss", res, err)
	}
	if res.LossCheck == nil {
		t.Fatalf("a loss the scanner forced carries no check: %+v", res)
	}

	gone := newRecoveryFixture(t)
	gone.openRecord(t, hs)
	if err := gone.j.MarkWriterComplete(context.Background(), hs.RunID); err != nil {
		t.Fatal(err)
	}
	res, err = gone.recover(t, hs.RunID, hs)
	if err != nil || res.Outcome != RecoveryLoss {
		t.Fatalf("Recover = %+v, %v, want committed loss", res, err)
	}
	if res.LossCheck != nil {
		t.Fatalf("a loss no check refused carries check %+v", res.LossCheck)
	}
}

func TestRecoverReapsAnUnleasedRunsTokenLabelledCredentialObserver(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testHandoffSpec()
	fx.openRecord(t, hs)
	names := namesFor(hs.RunID)
	labels := fx.runLabels(hs.RunID)
	fx.worldVolume(t, names.Workspace, labels)
	fx.worldContainer(t, ContainerSpec{
		Size: testContainerSize, Name: names.CredObsPre, Image: hs.Agent.Image, Labels: labels,
	}, false)

	res, err := fx.recover(t, hs.RunID, hs)
	if err != nil || res.Outcome != RecoveryLoss {
		t.Fatalf("Recover = %+v, %v, want committed loss", res, err)
	}
	fx.assertReaped(t)
}

func TestRecoveredWriterWhoseStopFailsLeavesItsMemoryLimitKillUnjournaled(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testHandoffSpec()
	fx.openRecord(t, hs)
	names := namesFor(hs.RunID)
	fx.worldContainer(t, ContainerSpec{
		Size: testContainerSize,
		Name: names.Agent, Image: hs.Agent.Image, Command: hs.Agent.Command, Labels: fx.runLabels(hs.RunID),
	}, true)
	fx.rt.bootLogs = map[string][]byte{names.Agent: bootLogKilling(t, names.Agent)}
	fx.rt.onStop = func(string) error { return errors.New("fixture: stop refused") }

	claim := objectClaim{attempted: true}
	owner := Label{Key: ownershipLabelKey, Value: testRecoveryToken}
	_ = fx.backend(t).reapRecoveredAgent(context.Background(), hs.RunID, names.Agent, &claim, owner)
	if fx.rt.callIndex("journal-writer-memory-limit-kill "+hs.RunID) != -1 {
		t.Fatal("recovery journaled a memory-limit kill for a writer it could not stop")
	}
}

func TestRecoveryStrayCheckRefusesUnobservableLabelsWithoutReaping(t *testing.T) {
	t.Parallel()
	token := Label{Key: ownershipLabelKey, Value: testRecoveryToken}
	for name, tc := range map[string]struct {
		inspectObserves bool
		wantErr         bool
	}{
		"inspect proves it is not the run's": {inspectObserves: true, wantErr: false},
		"inspect cannot observe its labels":  {inspectObserves: false, wantErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fx := newRecoveryFixture(t)
			fx.worldContainer(t, ContainerSpec{
				Size: testContainerSize, Name: "freeside-other", Image: "img", Labels: runLabels("run-other"),
			}, false)
			fx.rt.onListContainers = func(list []ContainerSummary) ([]ContainerSummary, error) {
				for i := range list {
					list[i].LabelsObserved = false
				}
				return list, nil
			}
			fx.rt.onInspect = func(_ string, rep InspectReport) (InspectReport, error) {
				rep.LabelsObserved = tc.inspectObserves
				return rep, nil
			}
			err := fx.backend(t).verifyNoTokenStrayContainers(context.Background(), token)
			if (err != nil) != tc.wantErr {
				t.Fatalf("stray check = %v, want error %t", err, tc.wantErr)
			}
			if err != nil {
				wantCheckFailure(t, err, CheckRecovery)
			}
			if fx.rt.callIndex("delete-container freeside-other") != -1 {
				t.Fatal("the stray check reaped a container")
			}
		})
	}
}

func TestRecoveredRoleRerunRefusesALeftoverItCannotProveIsTheRuns(t *testing.T) {
	t.Parallel()
	token := Label{Key: ownershipLabelKey, Value: testRecoveryToken}
	for name, unobservable := range map[string]bool{"foreign": false, "unprovable": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fx := newRecoveryFixture(t)
			fx.worldContainer(t, ContainerSpec{
				Size: testContainerSize, Name: "freeside-squatter", Image: "img", Labels: runLabels("run-other"),
			}, false)
			if unobservable {
				fx.rt.onListContainers = func(list []ContainerSummary) ([]ContainerSummary, error) {
					for i := range list {
						list[i].LabelsObserved = false
					}
					return list, nil
				}
				fx.rt.onInspect = func(_ string, rep InspectReport) (InspectReport, error) {
					rep.LabelsObserved = false
					return rep, nil
				}
			}
			claim := objectClaim{attempted: true}
			err := fx.backend(t).reapRecoveredContainer(context.Background(), "freeside-squatter", &claim, token)
			wantCheckFailure(t, err, CheckRecovery)
			if fx.rt.callIndex("delete-container freeside-squatter") != -1 {
				t.Fatal("recovery deleted a leftover it could not prove is the run's")
			}
		})
	}
}
