package ward

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/export"
)

const testRecoveryToken = "00112233445566778899aabbccddeeff"

type recoveryFixture struct {
	*handoffFixture
	j *fakeJournal
	l *fakeLeaser
}

func newRecoveryFixture(t *testing.T) *recoveryFixture {
	t.Helper()
	fx := newHandoffFixture(t)
	j := fx.journalled()
	base := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	fx.cfg.Now = func() time.Time { return base }
	l := &fakeLeaser{rt: fx.rt}
	fx.cfg.AuthStoreLeaser = l
	return &recoveryFixture{handoffFixture: fx, j: j, l: l}
}

func (fx *recoveryFixture) openRecord(t *testing.T, hs HandoffSpec) HandoffJournalRecord {
	t.Helper()
	digest, err := specDigest(hs)
	if err != nil {
		t.Fatal(err)
	}
	rec := HandoffJournalRecord{
		RunID:          hs.RunID,
		OwnershipToken: testRecoveryToken,
		SpecDigest:     digest,
		OpenedAt:       time.Date(2026, 7, 1, 11, 0, 0, 0, time.UTC),
	}
	if hs.AuthStoreLease != nil {
		rec.Lease = &HandoffJournalLease{
			AuthIdentityID: hs.AuthStoreLease.AuthIdentityID,
			Holder:         hs.AuthStoreLease.Holder,
			Fence:          1,
			AcquiredAt:     rec.OpenedAt.Add(-time.Hour),
			ExpiresAt:      rec.OpenedAt.Add(100 * time.Hour),
		}
	}
	if err := fx.j.Begin(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

func (fx *recoveryFixture) runLabels(runID string) []Label {
	return []Label{{Key: labelKey, Value: runID}, {Key: ownershipLabelKey, Value: testRecoveryToken}}
}

func (fx *recoveryFixture) worldVolume(t *testing.T, name string, labels []Label) {
	t.Helper()
	if err := fx.rt.CreateVolume(context.Background(), name, 64, labels); err != nil {
		t.Fatal(err)
	}
}

func (fx *recoveryFixture) worldContainer(t *testing.T, spec ContainerSpec, running bool) {
	t.Helper()
	ctx := context.Background()
	if err := fx.rt.CreateContainer(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if running {
		if err := fx.rt.StartContainer(ctx, spec.Name); err != nil {
			t.Fatal(err)
		}
	}
}

func (fx *recoveryFixture) recover(t *testing.T, runID string, hs HandoffSpec) (*RecoveryResult, error) {
	t.Helper()
	res, err := fx.backend(t).Recover(context.Background(), runID, hs)
	if res != nil && res.ExportDir != "" {
		t.Cleanup(func() { _ = os.RemoveAll(res.ExportDir) })
	}
	return res, err
}

func (fx *recoveryFixture) wantClosed(t *testing.T, runID string, want HandoffJournalOutcome) {
	t.Helper()
	rec := fx.j.snapshot(runID)
	if rec == nil || rec.Outcome == nil || *rec.Outcome != want {
		t.Fatalf("journal record = %+v, want closed as %q", rec, want)
	}
}

func (fx *recoveryFixture) wantOpen(t *testing.T, runID string) {
	t.Helper()
	rec := fx.j.snapshot(runID)
	if rec == nil || rec.Outcome != nil {
		t.Fatalf("journal record = %+v, want open", rec)
	}
}

func TestRecoveryOutcomeEnum(t *testing.T) {
	t.Parallel()
	for _, o := range AllRecoveryOutcomes {
		if !o.valid() {
			t.Errorf("registered outcome %q reports invalid", o)
		}
	}
	if RecoveryOutcome("").valid() {
		t.Error("zero RecoveryOutcome reports valid")
	}
}

func TestRecoverRefusals(t *testing.T) {
	t.Parallel()
	completed := HandoffCompleted
	cases := []struct {
		name    string
		prepare func(t *testing.T, fx *recoveryFixture) (string, HandoffSpec)
		wantErr error
	}{
		{"malformed token", func(t *testing.T, fx *recoveryFixture) (string, HandoffSpec) {
			hs := testHandoffSpec()
			rec := fx.openRecord(t, hs)
			rec.OwnershipToken = "not-hex"
			fx.j.put(rec)
			return hs.RunID, hs
		}, ErrInvalidJournalRecord},
		{"completed record without writer proof", func(t *testing.T, fx *recoveryFixture) (string, HandoffSpec) {
			hs := testHandoffSpec()
			rec := fx.openRecord(t, hs)
			rec.Outcome = &completed
			rec.ExportDir = filepath.Join(os.TempDir(), "freeside-handoff-"+hs.RunID+"-out-fixture")
			fx.j.put(rec)
			return hs.RunID, hs
		}, ErrInvalidJournalRecord},
		{"completed record with foreign export path", func(t *testing.T, fx *recoveryFixture) (string, HandoffSpec) {
			hs := testHandoffSpec()
			rec := fx.openRecord(t, hs)
			rec.Outcome = &completed
			rec.WriterComplete = true
			rec.ExportDir = t.TempDir()
			fx.j.put(rec)
			return hs.RunID, hs
		}, ErrInvalidJournalRecord},
		{"spec names another run", func(t *testing.T, fx *recoveryFixture) (string, HandoffSpec) {
			hs := testHandoffSpec()
			fx.openRecord(t, hs)
			other := hs
			other.RunID = "other-run"
			return hs.RunID, other
		}, ErrInvalidJournalRecord},
		{"lease disagreement", func(t *testing.T, fx *recoveryFixture) (string, HandoffSpec) {
			hs := testHandoffSpec()
			rec := fx.openRecord(t, hs)
			rec.Lease = &HandoffJournalLease{AuthIdentityID: "id", Holder: "h", Fence: 1}
			fx.j.put(rec)
			return hs.RunID, hs
		}, ErrInvalidJournalRecord},
		{"writer-complete leased record without pre-digest", func(t *testing.T, fx *recoveryFixture) (string, HandoffSpec) {
			hs := testLeasedHandoffSpec()
			rec := fx.openRecord(t, hs)
			rec.WriterComplete = true
			fx.j.put(rec)
			return hs.RunID, hs
		}, ErrInvalidJournalRecord},
		{"record lease names another identity", func(t *testing.T, fx *recoveryFixture) (string, HandoffSpec) {
			hs := testLeasedHandoffSpec()
			rec := fx.openRecord(t, hs)
			rec.Lease.AuthIdentityID = "other-identity"
			fx.j.put(rec)
			return hs.RunID, hs
		}, ErrInvalidJournalRecord},
		{"record lease names another holder", func(t *testing.T, fx *recoveryFixture) (string, HandoffSpec) {
			hs := testLeasedHandoffSpec()
			rec := fx.openRecord(t, hs)
			rec.Lease.Holder = "usurper"
			fx.j.put(rec)
			return hs.RunID, hs
		}, ErrInvalidJournalRecord},
		{"writer-complete seeded record without observed base", func(t *testing.T, fx *recoveryFixture) (string, HandoffSpec) {
			hs := testHandoffSpec()
			hs.Seed = WorkspaceSeed{Mode: SeedBaseCheckout, SourceDir: "/tmp/seed-fixture", Base: testBaseRevision()}
			rec := fx.openRecord(t, hs)
			rec.WriterComplete = true
			fx.j.put(rec)
			return hs.RunID, hs
		}, ErrInvalidJournalRecord},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newRecoveryFixture(t)
			runID, hs := tc.prepare(t, fx)
			_, err := fx.recover(t, runID, hs)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("Recover = %v, want %v", err, tc.wantErr)
			}
			for _, c := range fx.rt.calls {
				if !strings.HasPrefix(c, "journal-") {
					t.Errorf("runtime call %q happened during a refusal", c)
				}
			}
		})
	}
}

func TestRecoverRefusesMismatchedBoundAuthStoreVolume(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testLeasedHandoffSpec()
	fx.openRecord(t, hs)
	fx.l.volume = "other-provider-cred"

	_, err := fx.recover(t, hs.RunID, hs)
	if !errors.Is(err, ErrInvalidJournalRecord) {
		t.Fatalf("Recover = %v, want ErrInvalidJournalRecord", err)
	}
	for _, call := range fx.rt.calls {
		if strings.HasPrefix(call, "journal-") || strings.HasPrefix(call, "identity-volume ") {
			continue
		}
		t.Errorf("runtime call %q happened after the binding refusal", call)
	}
	if !slices.Equal(fx.l.volumeHolders, []domain.InvocationID{hs.AuthStoreLease.Holder}) {
		t.Errorf("volume looked up for holders %v, want the lease claim's holder %q",
			fx.l.volumeHolders, hs.AuthStoreLease.Holder)
	}
}

type deadlineJournal struct {
	*fakeJournal
	sawDeadline bool
}

func (j *deadlineJournal) Get(ctx context.Context, runID string) (HandoffJournalRecord, error) {
	_, j.sawDeadline = ctx.Deadline()
	return j.fakeJournal.Get(ctx, runID)
}

func TestAuditRunAbsentDetachesFromExpiredContext(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	b := fx.backend(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := b.auditRunAbsent(ctx, testOwnershipLabel()); err != nil {
		t.Fatalf("audit under an expired context = %v, want a clean detached pass", err)
	}
}

func TestRecoverBoundsDurableReads(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testHandoffSpec()
	fx.openRecord(t, hs)
	dj := &deadlineJournal{fakeJournal: fx.j}
	fx.cfg.Journal = dj

	if _, err := fx.recover(t, hs.RunID, hs); err != nil {
		t.Fatalf("Recover = %v, want committed loss", err)
	}
	if !dj.sawDeadline {
		t.Fatal("the journal read ran outside the recovery deadline")
	}
}

func TestRecoverMissingRecordRefuses(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testHandoffSpec()
	if _, err := fx.recover(t, hs.RunID, hs); err == nil {
		t.Fatal("Recover of an unjournalled run succeeded")
	}
	for _, c := range fx.rt.calls {
		if !strings.HasPrefix(c, "journal-") {
			t.Errorf("runtime call %q happened during a refusal", c)
		}
	}
}

func TestRecoverNilJournalRefuses(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testHandoffSpec()
	fx.openRecord(t, hs)
	fx.cfg.Journal = nil

	_, err := fx.recover(t, hs.RunID, hs)
	wantCheckFailure(t, err, CheckRecovery)
}

func TestRecoverLeasedNilLeaserRefuses(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testLeasedHandoffSpec()
	fx.openRecord(t, hs)
	fx.cfg.AuthStoreLeaser = nil

	_, err := fx.recover(t, hs.RunID, hs)
	wantCheckFailure(t, err, CheckRecovery)
	fx.wantOpen(t, hs.RunID)
}

func TestRecoverPreWriterCompleteTearsDownAndCommitsLoss(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testHandoffSpec()
	fx.openRecord(t, hs)
	names := namesFor(hs.RunID)
	labels := fx.runLabels(hs.RunID)
	fx.worldVolume(t, names.Workspace, labels)
	fx.worldContainer(t, ContainerSpec{
		Size: testContainerSize,
		Name: names.Agent, Image: hs.Agent.Image, Command: hs.Agent.Command, Labels: labels,
	}, true)
	if err := fx.rt.CreateNetwork(context.Background(), names.Network, labels); err != nil {
		t.Fatal(err)
	}

	res, err := fx.recover(t, hs.RunID, hs)
	if err != nil {
		t.Fatalf("Recover = %v, want committed loss", err)
	}
	if res.Outcome != RecoveryLoss {
		t.Fatalf("Outcome = %q, want loss", res.Outcome)
	}
	fx.wantClosed(t, hs.RunID, HandoffLoss)
	fx.assertReaped(t)
}

func TestRecoverSpecMismatchTearsDownAndCommitsLoss(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testHandoffSpec()
	fx.openRecord(t, hs)
	names := namesFor(hs.RunID)
	labels := fx.runLabels(hs.RunID)
	fx.worldVolume(t, names.Workspace, labels)
	fx.worldContainer(t, ContainerSpec{
		Size: testContainerSize,
		Name: names.Agent, Image: hs.Agent.Image, Command: hs.Agent.Command, Labels: labels,
	}, true)
	if err := fx.rt.CreateNetwork(context.Background(), names.Network, labels); err != nil {
		t.Fatal(err)
	}
	diverged := hs
	diverged.Agent.Command = []string{"sh", "-c", "false"}

	res, err := fx.recover(t, hs.RunID, diverged)
	if err != nil {
		t.Fatalf("Recover = %v, want committed loss", err)
	}
	if res.Outcome != RecoveryLoss || res.LossCause == "" {
		t.Fatalf("result = %+v, want a loss naming its cause", res)
	}
	fx.wantClosed(t, hs.RunID, HandoffLoss)
	fx.assertReaped(t)
}

func divergedSpec(hs HandoffSpec) HandoffSpec {
	hs.Agent.Command = []string{"sh", "-c", "false"}
	return hs
}

func TestRecoverSpecMismatchReleasesLeaseAfterCleanAudit(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testLeasedHandoffSpec()
	rec := fx.openRecord(t, hs)
	fx.l.lease = domain.AuthStoreMutationLease{
		AuthIdentityID: rec.Lease.AuthIdentityID, Holder: rec.Lease.Holder, Fence: rec.Lease.Fence,
		AcquiredAt: rec.Lease.AcquiredAt, ExpiresAt: rec.Lease.ExpiresAt,
	}

	res, err := fx.recover(t, hs.RunID, divergedSpec(hs))
	if err != nil {
		t.Fatalf("Recover = %v, want committed loss", err)
	}
	if res.Outcome != RecoveryLoss {
		t.Fatalf("Outcome = %q, want loss", res.Outcome)
	}
	if !fx.l.released {
		t.Fatal("lease was not released after the clean audit")
	}
	fx.wantClosed(t, hs.RunID, HandoffLoss)
}

func TestRecoverSpecMismatchTokenOrphanBlocksLeaseRelease(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testLeasedHandoffSpec()
	rec := fx.openRecord(t, hs)
	fx.l.lease = domain.AuthStoreMutationLease{
		AuthIdentityID: rec.Lease.AuthIdentityID, Holder: rec.Lease.Holder, Fence: rec.Lease.Fence,
		AcquiredAt: rec.Lease.AcquiredAt, ExpiresAt: rec.Lease.ExpiresAt,
	}
	fx.worldVolume(t, "stray-detached-volume", fx.runLabels(hs.RunID))

	_, err := fx.recover(t, hs.RunID, divergedSpec(hs))
	wantCheckFailure(t, err, CheckRecovery)
	fx.wantOpen(t, hs.RunID)
	if fx.rt.callIndex("lease-release "+string(rec.Lease.AuthIdentityID)) != -1 || fx.l.released {
		t.Fatal("lease released despite the surviving token orphan")
	}
}

func TestRecoverSpecMismatchReleasesReadHoldAfterCleanAudit(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testReadHeldHandoffSpec("run-read-mismatch", "inv-a")
	opened := time.Date(2026, 7, 1, 11, 0, 0, 0, time.UTC)
	hold, err := fx.l.grantRead("identity-fixture", "inv-a", opened, opened.Add(100*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	fx.putReadHeldRecord(t, hs, hold)

	res, err := fx.recover(t, hs.RunID, divergedSpec(hs))
	if err != nil {
		t.Fatalf("Recover = %v, want committed loss", err)
	}
	if res.Outcome != RecoveryLoss {
		t.Fatalf("Outcome = %q, want loss", res.Outcome)
	}
	if n := fx.l.liveReadHolds(); n != 0 {
		t.Fatalf("live read holds = %d, want the recorded window released", n)
	}
	fx.wantClosed(t, hs.RunID, HandoffLoss)
}

func TestRecoverSpecMismatchNeverAdoptsWriterComplete(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testHandoffSpec()
	fx.openRecord(t, hs)
	if err := fx.j.MarkWriterComplete(context.Background(), hs.RunID); err != nil {
		t.Fatal(err)
	}
	names := namesFor(hs.RunID)
	fx.worldVolume(t, names.Workspace, fx.runLabels(hs.RunID))

	res, err := fx.recover(t, hs.RunID, divergedSpec(hs))
	if err != nil {
		t.Fatalf("Recover = %v, want committed loss", err)
	}
	if res.Outcome != RecoveryLoss || res.ExportDir != "" {
		t.Fatalf("result = %+v, want a loss with no export", res)
	}
	if fx.rt.callIndex("create-container "+names.Exporter) != -1 {
		t.Fatal("a mismatched spec started an exporter")
	}
	fx.wantClosed(t, hs.RunID, HandoffLoss)
	fx.assertReaped(t)
}

func TestRecoverSpecMismatchHonorsCancellation(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testHandoffSpec()
	fx.openRecord(t, hs)
	if err := fx.j.MarkCancellationRequested(context.Background(), hs.RunID); err != nil {
		t.Fatal(err)
	}
	fx.worldVolume(t, namesFor(hs.RunID).Workspace, fx.runLabels(hs.RunID))

	res, err := fx.recover(t, hs.RunID, divergedSpec(hs))
	if err != nil {
		t.Fatalf("Recover = %v, want committed cancellation", err)
	}
	if res.Outcome != RecoveryCanceled {
		t.Fatalf("Outcome = %q, want canceled", res.Outcome)
	}
	fx.wantClosed(t, hs.RunID, HandoffCanceled)
	fx.assertReaped(t)
}

func TestRecoverSpecMismatchLeavesClosedExportAlone(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testHandoffSpec()
	rec := fx.openRecord(t, hs)
	exportDir := filepath.Join(fx.cfg.ExportRoot, "freeside-handoff-"+hs.RunID+"-out-fixture")
	if err := os.Mkdir(exportDir, 0o700); err != nil {
		t.Fatal(err)
	}
	completed := HandoffCompleted
	rec.WriterComplete = true
	rec.ExportDir = exportDir
	rec.Outcome = &completed
	fx.j.put(rec)
	callsBefore := len(fx.rt.calls)

	res, err := fx.recover(t, hs.RunID, divergedSpec(hs))
	if err != nil {
		t.Fatalf("Recover = %v, want a reported loss", err)
	}
	if res.Outcome != RecoveryLoss || res.ExportDir != "" {
		t.Fatalf("result = %+v, want a loss with no export", res)
	}
	for _, c := range fx.rt.calls[callsBefore:] {
		if !strings.HasPrefix(c, "journal-") {
			t.Errorf("closed-record recovery touched the runtime: %q", c)
		}
	}
	if _, err := os.Stat(exportDir); err != nil {
		t.Fatalf("recorded export directory was disturbed: %v", err)
	}
	fx.wantClosed(t, hs.RunID, HandoffCompleted)
}

func TestRecoverUnamendedNonzeroMarkerCommitsFailure(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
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

	res, err := fx.recover(t, hs.RunID, hs)
	if err != nil {
		t.Fatalf("Recover = %v, want committed failure", err)
	}
	if res.Outcome != RecoveryFailed || res.FailureStatus != 9 {
		t.Fatalf("result = %+v, want failed status 9", res)
	}
	rec := fx.j.snapshot(hs.RunID)
	if rec.WriterFailureStatus == nil || *rec.WriterFailureStatus != 9 {
		t.Fatalf("record = %+v, want durable status 9", rec)
	}
	fx.wantClosed(t, hs.RunID, HandoffFailed)
	fx.assertReaped(t)
}

func TestRecoverUnamendedMemoryLimitKillNamesTheKill(t *testing.T) {
	t.Parallel()
	for _, running := range []bool{false, true} {
		t.Run(fmt.Sprintf("running=%v", running), func(t *testing.T) {
			fx := newRecoveryFixture(t)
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
			}, running)
			fx.rt.writerStatus = 137
			fx.rt.bootLogs = map[string][]byte{names.Agent: bootLogKilling(t, names.Agent)}

			res, err := fx.recover(t, hs.RunID, hs)
			if err != nil {
				t.Fatalf("Recover = %v, want committed failure", err)
			}
			if res.Outcome != RecoveryFailed || res.FailureStatus != 137 || !res.MemoryLimitKill {
				t.Fatalf("result = %+v, want failed status 137 naming the kill", res)
			}
			if rec := fx.j.snapshot(hs.RunID); !rec.WriterMemoryLimitKill {
				t.Fatalf("record = %+v, want the durable kill", rec)
			}
			kill := slices.Index(fx.rt.calls, "journal-writer-memory-limit-kill "+hs.RunID)
			deleted := slices.Index(fx.rt.calls, "delete-container "+names.Agent)
			if kill < 0 || deleted < 0 || kill > deleted {
				t.Fatalf("kill amendment at %d, agent delete at %d; want the amendment first:\n%v", kill, deleted, fx.rt.calls)
			}
			fx.wantClosed(t, hs.RunID, HandoffFailed)
			fx.assertReaped(t)
		})
	}
}

func TestRecoverJournaledMemoryLimitKillNamesTheFailure(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testHandoffSpec()
	hs.Agent.OutcomeMarkerPath = fx.cfg.WorkspaceTarget + "/.freeside/evidence/writer-outcome"
	hs.Agent.Command = []string{"sh", "-c", "run; echo " + WriterNoncePlaceholder}
	fx.openRecord(t, hs)
	if err := fx.j.MarkWriterMemoryLimitKill(context.Background(), hs.RunID); err != nil {
		t.Fatal(err)
	}
	fx.worldVolume(t, namesFor(hs.RunID).Workspace, fx.runLabels(hs.RunID))
	fx.rt.writerStatus = 137

	res, err := fx.recover(t, hs.RunID, hs)
	if err != nil {
		t.Fatalf("Recover = %v, want committed failure", err)
	}
	if res.Outcome != RecoveryFailed || res.FailureStatus != 137 || !res.MemoryLimitKill {
		t.Fatalf("result = %+v, want failed status 137 naming the kill", res)
	}
	fx.wantClosed(t, hs.RunID, HandoffFailed)
	fx.assertReaped(t)
}

func TestRecoverAmendedMemoryLimitKillReportsIt(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testHandoffSpec()
	hs.Agent.OutcomeMarkerPath = fx.cfg.WorkspaceTarget + "/.freeside/evidence/writer-outcome"
	hs.Agent.Command = []string{"sh", "-c", "run; echo " + WriterNoncePlaceholder}
	fx.openRecord(t, hs)
	if err := fx.j.MarkWriterMemoryLimitKill(context.Background(), hs.RunID); err != nil {
		t.Fatal(err)
	}
	if err := fx.j.MarkWriterFailed(context.Background(), hs.RunID, 137); err != nil {
		t.Fatal(err)
	}

	res, err := fx.recover(t, hs.RunID, hs)
	if err != nil {
		t.Fatalf("Recover = %v, want committed failure", err)
	}
	if res.Outcome != RecoveryFailed || res.FailureStatus != 137 || !res.MemoryLimitKill {
		t.Fatalf("result = %+v, want failed status 137 naming the kill", res)
	}
	fx.wantClosed(t, hs.RunID, HandoffFailed)
}

func TestRecoverWriterCompleteAdoptsToVerifiedExport(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testHandoffSpec()
	rec := fx.openRecord(t, hs)
	names := namesFor(hs.RunID)
	if err := fx.j.MarkWriterComplete(context.Background(), hs.RunID); err != nil {
		t.Fatal(err)
	}
	rec.WriterComplete = true
	fx.worldVolume(t, names.Workspace, fx.runLabels(hs.RunID))

	res, err := fx.recover(t, hs.RunID, hs)
	if err != nil {
		t.Fatalf("Recover = %v, want adoption", err)
	}
	if res.Outcome != RecoveryExported {
		t.Fatalf("Outcome = %q (loss cause %q), want exported", res.Outcome, res.LossCause)
	}
	if len(res.Manifest.Entries) != 1 {
		t.Errorf("Manifest entries = %d, want the fixture archive's 1", len(res.Manifest.Entries))
	}
	if _, err := os.Stat(res.ExportDir); err != nil {
		t.Errorf("released output dir: %v", err)
	}
	fx.wantClosed(t, hs.RunID, HandoffCompleted)
	fx.assertReaped(t)

	callsBefore := len(fx.rt.calls)
	replayed, err := fx.recover(t, hs.RunID, hs)
	if err != nil {
		t.Fatalf("Recover closed completed record = %v, want replay", err)
	}
	if replayed.Outcome != RecoveryExported || replayed.ExportDir != res.ExportDir ||
		len(replayed.Manifest.Entries) != 1 {
		t.Fatalf("replayed result = %#v, want authenticated completed export", replayed)
	}
	for _, c := range fx.rt.calls[callsBefore:] {
		if !strings.HasPrefix(c, "journal-") {
			t.Errorf("completed replay touched the runtime: %q", c)
		}
	}
	manifestPath := filepath.Join(res.ExportDir, export.ManifestFilename)
	validManifest, err := os.ReadFile(manifestPath) //nolint:gosec // G304: fixed leaf under the ward-owned fixture export
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.recover(t, hs.RunID, hs); !errors.Is(err, ErrConformance) {
		t.Fatalf("Recover tampered completed export = %v, want conformance refusal", err)
	}
	externalManifest := filepath.Join(t.TempDir(), "manifest.json")
	if err := os.WriteFile(externalManifest, validManifest, 0o600); err != nil { //nolint:gosec // G703: fixed leaf under t.TempDir
		t.Fatal(err)
	}
	if err := os.Remove(manifestPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(externalManifest, manifestPath); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.recover(t, hs.RunID, hs); !errors.Is(err, ErrConformance) {
		t.Fatalf("Recover symlinked completed export = %v, want conformance refusal", err)
	}
	if _, err := os.Stat(res.ExportDir); err != nil {
		t.Fatalf("tampered completed export was removed: %v", err)
	}
}

func TestRecoverWriterCompleteWorkspaceGoneCommitsLoss(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testHandoffSpec()
	fx.openRecord(t, hs)
	if err := fx.j.MarkWriterComplete(context.Background(), hs.RunID); err != nil {
		t.Fatal(err)
	}

	res, err := fx.recover(t, hs.RunID, hs)
	if err != nil {
		t.Fatalf("Recover = %v, want committed loss", err)
	}
	if res.Outcome != RecoveryLoss || res.LossCause == "" {
		t.Fatalf("result = %+v, want loss with a cause", res)
	}
	fx.wantClosed(t, hs.RunID, HandoffLoss)
}

func TestRecoverForeignWorkspaceCommitsLossUntouched(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testHandoffSpec()
	fx.openRecord(t, hs)
	if err := fx.j.MarkWriterComplete(context.Background(), hs.RunID); err != nil {
		t.Fatal(err)
	}
	names := namesFor(hs.RunID)
	foreign := []Label{
		{Key: labelKey, Value: hs.RunID},
		{Key: ownershipLabelKey, Value: "ffffffffffffffffffffffffffffffff"},
	}
	fx.worldVolume(t, names.Workspace, foreign)

	res, err := fx.recover(t, hs.RunID, hs)
	if err != nil {
		t.Fatalf("Recover = %v, want committed loss", err)
	}
	if res.Outcome != RecoveryLoss {
		t.Fatalf("Outcome = %q, want loss", res.Outcome)
	}
	fx.wantClosed(t, hs.RunID, HandoffLoss)
	fx.rt.mu.Lock()
	_, survives := fx.rt.vols[names.Workspace]
	fx.rt.mu.Unlock()
	if !survives {
		t.Fatal("foreign workspace was deleted by another run's recovery")
	}
}

func TestRecoverUnprovableWorkspaceErrsWithoutLoss(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testHandoffSpec()
	fx.openRecord(t, hs)
	if err := fx.j.MarkWriterComplete(context.Background(), hs.RunID); err != nil {
		t.Fatal(err)
	}
	names := namesFor(hs.RunID)
	fx.worldVolume(t, names.Workspace, fx.runLabels(hs.RunID))
	strip := func(v VolumeSummary) VolumeSummary {
		if v.Name == names.Workspace {
			v.Labels = nil
			v.LabelsObserved = false
		}
		return v
	}
	fx.rt.onListVolumes = func(list []VolumeSummary) ([]VolumeSummary, error) {
		for i := range list {
			list[i] = strip(list[i])
		}
		return list, nil
	}
	fx.rt.onInspectVolume = func(_ string, v VolumeSummary) (VolumeSummary, error) {
		return strip(v), nil
	}

	_, err := fx.recover(t, hs.RunID, hs)
	wantCheckFailure(t, err, CheckRecovery)
	fx.wantOpen(t, hs.RunID)
}

func TestRecoverTokenOrphanFailsAudit(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testHandoffSpec()
	fx.openRecord(t, hs)
	fx.worldVolume(t, "stray-detached-volume", fx.runLabels(hs.RunID))

	_, err := fx.recover(t, hs.RunID, hs)
	wantCheckFailure(t, err, CheckRecovery)
	fx.wantOpen(t, hs.RunID)
	fx.rt.mu.Lock()
	_, survives := fx.rt.vols["stray-detached-volume"]
	fx.rt.mu.Unlock()
	if !survives {
		t.Fatal("audit deleted the orphan; the audit only observes")
	}
}

func TestRecoverClosedLossIsIdempotent(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testHandoffSpec()
	fx.openRecord(t, hs)

	if _, err := fx.recover(t, hs.RunID, hs); err != nil {
		t.Fatalf("first Recover = %v, want committed loss", err)
	}
	callsBefore := len(fx.rt.calls)
	replayed, err := fx.recover(t, hs.RunID, hs)
	if err != nil || replayed.Outcome != RecoveryLoss {
		t.Fatalf("second Recover = (%#v, %v), want durable loss replay", replayed, err)
	}
	for _, c := range fx.rt.calls[callsBefore:] {
		if !strings.HasPrefix(c, "journal-") {
			t.Errorf("second recovery touched the runtime: %q", c)
		}
	}
}

func TestRecoverLeasedLapsedWindowTolerated(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testLeasedHandoffSpec()
	fx.openRecord(t, hs)
	fx.l.lease = domain.AuthStoreMutationLease{
		AuthIdentityID: hs.AuthStoreLease.AuthIdentityID, Holder: hs.AuthStoreLease.Holder, Fence: 1,
		AcquiredAt: time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC),
		ExpiresAt:  time.Date(2026, 7, 1, 11, 30, 0, 0, time.UTC),
	}
	fx.l.onRelease = func(domain.AuthIdentityID, domain.InvocationID, int64, time.Time) error {
		return fmt.Errorf("release auth store mutation lease: %w", ErrLeaseWindowEnded)
	}

	res, err := fx.recover(t, hs.RunID, hs)
	if err != nil {
		t.Fatalf("Recover = %v, want committed loss despite the lapsed window", err)
	}
	if res.Outcome != RecoveryLoss {
		t.Fatalf("Outcome = %q, want loss", res.Outcome)
	}
	fx.wantClosed(t, hs.RunID, HandoffLoss)
}

func TestRecoverLeasedReleaseFailureKeepsRecordOpen(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testLeasedHandoffSpec()
	rec := fx.openRecord(t, hs)
	fx.l.lease = domain.AuthStoreMutationLease{
		AuthIdentityID: rec.Lease.AuthIdentityID, Holder: rec.Lease.Holder, Fence: rec.Lease.Fence,
		AcquiredAt: rec.OpenedAt.Add(-time.Hour), ExpiresAt: rec.OpenedAt.Add(100 * time.Hour),
	}
	fx.l.onRelease = func(domain.AuthIdentityID, domain.InvocationID, int64, time.Time) error {
		return errors.New("fixture: store unavailable")
	}

	_, err := fx.recover(t, hs.RunID, hs)
	if err == nil {
		t.Fatal("Recover succeeded despite the failed release")
	}
	fx.wantOpen(t, hs.RunID)
}

func TestRecoverAdoptionConformanceFailureCommitsLoss(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	fx.cfg.Scanner = scannerFunc(func(context.Context, string) error {
		return errors.New("fixture: refuse every export")
	})
	hs := testHandoffSpec()
	fx.openRecord(t, hs)
	if err := fx.j.MarkWriterComplete(context.Background(), hs.RunID); err != nil {
		t.Fatal(err)
	}
	fx.worldVolume(t, namesFor(hs.RunID).Workspace, fx.runLabels(hs.RunID))

	res, err := fx.recover(t, hs.RunID, hs)
	if err != nil {
		t.Fatalf("Recover = %v, want committed loss", err)
	}
	if res.Outcome != RecoveryLoss || !strings.Contains(res.LossCause, "export") {
		t.Fatalf("result = %+v, want loss caused at the export", res)
	}
	if res.ExportDir != "" {
		t.Error("a refused export was still released")
	}
	fx.wantClosed(t, hs.RunID, HandoffLoss)
	fx.assertReaped(t)
}

func TestRecoverAdoptionOperationalFailureRetryable(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testHandoffSpec()
	names := namesFor(hs.RunID)
	fx.openRecord(t, hs)
	if err := fx.j.MarkWriterComplete(context.Background(), hs.RunID); err != nil {
		t.Fatal(err)
	}
	fx.worldVolume(t, names.Workspace, fx.runLabels(hs.RunID))
	fail := true
	fx.rt.onCreateContainer = func(spec ContainerSpec) error {
		if fail && spec.Name == names.Exporter {
			return errors.New("fixture: runtime hiccup")
		}
		return nil
	}

	if _, err := fx.recover(t, hs.RunID, hs); err == nil {
		t.Fatal("Recover succeeded despite the runtime failure")
	}
	fx.wantOpen(t, hs.RunID)
	fx.rt.mu.Lock()
	_, workspaceSurvives := fx.rt.vols[names.Workspace]
	fx.rt.mu.Unlock()
	if !workspaceSurvives {
		t.Fatal("an operational failure destroyed the still-adoptable workspace")
	}
	fail = false
	res, err := fx.recover(t, hs.RunID, hs)
	if err != nil {
		t.Fatalf("retried Recover = %v, want adoption", err)
	}
	if res.Outcome != RecoveryExported {
		t.Fatalf("retried Outcome = %q (loss cause %q), want exported", res.Outcome, res.LossCause)
	}
	fx.wantClosed(t, hs.RunID, HandoffCompleted)
	fx.assertReaped(t)
}

func TestRecoverLeasedObserverFailureRetryable(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testLeasedHandoffSpec()
	rec := fx.openRecord(t, hs)
	names := namesFor(hs.RunID)
	if err := fx.j.MarkCredentialObserved(context.Background(), hs.RunID, strings.Repeat("ab", 32)); err != nil {
		t.Fatal(err)
	}
	if err := fx.j.MarkWriterComplete(context.Background(), hs.RunID); err != nil {
		t.Fatal(err)
	}
	fx.l.lease = domain.AuthStoreMutationLease{
		AuthIdentityID: rec.Lease.AuthIdentityID, Holder: rec.Lease.Holder, Fence: rec.Lease.Fence,
		AcquiredAt: rec.OpenedAt.Add(-time.Hour), ExpiresAt: rec.OpenedAt.Add(100 * time.Hour),
	}
	fx.worldVolume(t, names.Workspace, fx.runLabels(hs.RunID))
	fail := true
	fx.rt.onCreateContainer = func(spec ContainerSpec) error {
		if fail && spec.Name == names.CredObsPost {
			return errors.New("fixture: attach collision")
		}
		return nil
	}

	if _, err := fx.recover(t, hs.RunID, hs); err == nil {
		t.Fatal("Recover succeeded despite the observer failure")
	}
	fx.wantOpen(t, hs.RunID)
	fx.rt.mu.Lock()
	_, workspaceSurvives := fx.rt.vols[names.Workspace]
	fx.rt.mu.Unlock()
	if !workspaceSurvives {
		t.Fatal("an observer failure destroyed the completed workspace")
	}
	fail = false
	res, err := fx.recover(t, hs.RunID, hs)
	if err != nil {
		t.Fatalf("retried Recover = %v, want adoption", err)
	}
	if res.Outcome != RecoveryExported || !res.AuthStore.Leased {
		t.Fatalf("retried result = %+v, want a leased export", res)
	}
	if !res.AuthStore.AcquiredAt.Equal(rec.Lease.AcquiredAt) || !res.AuthStore.ExpiresAt.Equal(rec.Lease.ExpiresAt) {
		t.Errorf("recovered window = [%v, %v], want the recorded [%v, %v]",
			res.AuthStore.AcquiredAt, res.AuthStore.ExpiresAt, rec.Lease.AcquiredAt, rec.Lease.ExpiresAt)
	}
	fx.wantClosed(t, hs.RunID, HandoffCompleted)
}

func TestRecoverLapsedWindowReportsAttestationLost(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testLeasedHandoffSpec()
	rec := fx.openRecord(t, hs)
	names := namesFor(hs.RunID)
	if err := fx.j.MarkCredentialObserved(context.Background(), hs.RunID, strings.Repeat("ab", 32)); err != nil {
		t.Fatal(err)
	}
	if err := fx.j.MarkWriterComplete(context.Background(), hs.RunID); err != nil {
		t.Fatal(err)
	}
	fx.l.lease = domain.AuthStoreMutationLease{
		AuthIdentityID: rec.Lease.AuthIdentityID, Holder: rec.Lease.Holder, Fence: rec.Lease.Fence,
		AcquiredAt: time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC),
		ExpiresAt:  time.Date(2026, 7, 1, 11, 30, 0, 0, time.UTC),
	}
	fx.worldVolume(t, names.Workspace, fx.runLabels(hs.RunID))

	res, err := fx.recover(t, hs.RunID, hs)
	if err != nil {
		t.Fatalf("Recover = %v, want adoption", err)
	}
	if res.Outcome != RecoveryExported || !res.AuthStore.Leased {
		t.Fatalf("result = %+v, want a leased export", res)
	}
	if res.AuthStore.PostAttested || res.AuthStore.PostDigest != "" || res.AuthStore.Mutated {
		t.Fatalf("AuthStore = %+v, want the post-write attestation reported as lost", res.AuthStore)
	}
	if res.AuthStore.PreDigest != strings.Repeat("ab", 32) {
		t.Errorf("PreDigest = %q, want the persisted pre-writer digest", res.AuthStore.PreDigest)
	}
	if fx.rt.callIndex("create-container "+names.CredObsPost) != -1 {
		t.Fatal("an observer ran outside the run's window")
	}
	if fx.rt.callIndex("lease-acquire "+string(rec.Lease.AuthIdentityID)) != -1 {
		t.Fatal("recovery took a window it cannot attribute an observation to")
	}
	fx.wantClosed(t, hs.RunID, HandoffCompleted)
}

func TestRecoverShortWindowSkipsObservation(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testLeasedHandoffSpec()
	rec := fx.openRecord(t, hs)
	names := namesFor(hs.RunID)
	rec.Lease.ExpiresAt = time.Date(2026, 7, 1, 12, 1, 0, 0, time.UTC)
	fx.j.put(rec)
	if err := fx.j.MarkCredentialObserved(context.Background(), hs.RunID, strings.Repeat("ab", 32)); err != nil {
		t.Fatal(err)
	}
	if err := fx.j.MarkWriterComplete(context.Background(), hs.RunID); err != nil {
		t.Fatal(err)
	}
	fx.l.lease = domain.AuthStoreMutationLease{
		AuthIdentityID: rec.Lease.AuthIdentityID, Holder: rec.Lease.Holder, Fence: rec.Lease.Fence,
		AcquiredAt: rec.Lease.AcquiredAt, ExpiresAt: rec.Lease.ExpiresAt,
	}
	fx.worldVolume(t, names.Workspace, fx.runLabels(hs.RunID))

	res, err := fx.recover(t, hs.RunID, hs)
	if err != nil {
		t.Fatalf("Recover = %v, want adoption", err)
	}
	if res.AuthStore.PostAttested || fx.rt.callIndex("create-container "+names.CredObsPost) != -1 {
		t.Fatal("an observer ran inside a window that cannot cover it")
	}
	if !fx.l.released {
		t.Fatal("the still-live short window was not released after the audit")
	}
	fx.wantClosed(t, hs.RunID, HandoffCompleted)
}

func TestRecoverExporterLifecycleFailureRetryable(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testHandoffSpec()
	names := namesFor(hs.RunID)
	fx.openRecord(t, hs)
	if err := fx.j.MarkWriterComplete(context.Background(), hs.RunID); err != nil {
		t.Fatal(err)
	}
	fx.worldVolume(t, names.Workspace, fx.runLabels(hs.RunID))
	fail := true
	fx.rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
		if fail && id == names.Exporter {
			return InspectReport{}, errors.New("fixture: transient inspect failure")
		}
		return rep, nil
	}

	if _, err := fx.recover(t, hs.RunID, hs); err == nil {
		t.Fatal("Recover succeeded despite the exporter inspect failure")
	}
	fx.wantOpen(t, hs.RunID)
	fx.rt.mu.Lock()
	_, workspaceSurvives := fx.rt.vols[names.Workspace]
	fx.rt.mu.Unlock()
	if !workspaceSurvives {
		t.Fatal("an exporter lifecycle failure destroyed the completed workspace")
	}
	fail = false
	res, err := fx.recover(t, hs.RunID, hs)
	if err != nil {
		t.Fatalf("retried Recover = %v, want adoption", err)
	}
	if res.Outcome != RecoveryExported {
		t.Fatalf("retried Outcome = %q (loss cause %q), want exported", res.Outcome, res.LossCause)
	}
	fx.wantClosed(t, hs.RunID, HandoffCompleted)
}

func TestRecoverTokenStrayContainerRefusesAdoption(t *testing.T) {
	t.Parallel()
	for _, stray := range []string{"ours", "foreign"} {
		t.Run(stray, func(t *testing.T) {
			fx := newRecoveryFixture(t)
			hs := testLeasedHandoffSpec()
			rec := fx.openRecord(t, hs)
			names := namesFor(hs.RunID)
			if err := fx.j.MarkCredentialObserved(context.Background(), hs.RunID, strings.Repeat("ab", 32)); err != nil {
				t.Fatal(err)
			}
			if err := fx.j.MarkWriterComplete(context.Background(), hs.RunID); err != nil {
				t.Fatal(err)
			}
			fx.l.lease = domain.AuthStoreMutationLease{
				AuthIdentityID: rec.Lease.AuthIdentityID, Holder: rec.Lease.Holder, Fence: rec.Lease.Fence,
				AcquiredAt: rec.Lease.AcquiredAt, ExpiresAt: rec.Lease.ExpiresAt,
			}
			fx.worldVolume(t, names.Workspace, fx.runLabels(hs.RunID))
			token := testRecoveryToken
			if stray == "foreign" {
				token = "ffffffffffffffffffffffffffffffff"
			}
			fx.worldContainer(t, ContainerSpec{
				Size: testContainerSize,
				Name: "unexpected-name", Image: "example.test/img@sha256:" + strings.Repeat("9", 64),
				Command: []string{"sh"},
				Labels:  []Label{{Key: labelKey, Value: hs.RunID}, {Key: ownershipLabelKey, Value: token}},
			}, true)

			res, err := fx.recover(t, hs.RunID, hs)
			if stray == "foreign" {
				if err != nil || res.Outcome != RecoveryExported {
					t.Fatalf("Recover beside a foreign stray = (%+v, %v), want adoption", res, err)
				}
				return
			}
			if err == nil {
				t.Fatal("Recover adopted beside a token-carrying stray")
			}
			if fx.rt.callIndex("create-container "+names.CredObsPost) != -1 {
				t.Fatal("the observer ran beside a token-carrying stray")
			}
			fx.rt.mu.Lock()
			_, straySurvives := fx.rt.ctrs["unexpected-name"]
			fx.rt.mu.Unlock()
			if !straySurvives {
				t.Fatal("recovery reaped a container it cannot name")
			}
			fx.wantOpen(t, hs.RunID)
		})
	}
}

func TestRecoverOversizeExportCommitsLoss(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	fx.cfg.MaxExportBytes = 1
	hs := testHandoffSpec()
	fx.openRecord(t, hs)
	if err := fx.j.MarkWriterComplete(context.Background(), hs.RunID); err != nil {
		t.Fatal(err)
	}
	fx.worldVolume(t, namesFor(hs.RunID).Workspace, fx.runLabels(hs.RunID))

	res, err := fx.recover(t, hs.RunID, hs)
	if err != nil {
		t.Fatalf("Recover = %v, want committed loss", err)
	}
	if res.Outcome != RecoveryLoss || !strings.Contains(res.LossCause, "export") {
		t.Fatalf("result = %+v, want loss caused at export verification", res)
	}
	fx.wantClosed(t, hs.RunID, HandoffLoss)
}

func TestRecoverVerifyExportOperationalFailureRetryable(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testHandoffSpec()
	names := namesFor(hs.RunID)
	fx.openRecord(t, hs)
	if err := fx.j.MarkWriterComplete(context.Background(), hs.RunID); err != nil {
		t.Fatal(err)
	}
	fx.worldVolume(t, names.Workspace, fx.runLabels(hs.RunID))
	fail := true
	fx.rt.onExport = func(id string, dest io.Writer) error {
		if fail && id == names.Exporter {
			_, _ = dest.Write([]byte("not a tar header"))
		}
		return nil
	}

	if _, err := fx.recover(t, hs.RunID, hs); err == nil {
		t.Fatal("Recover succeeded despite the corrupt archive")
	}
	fx.wantOpen(t, hs.RunID)
	fx.rt.mu.Lock()
	_, workspaceSurvives := fx.rt.vols[names.Workspace]
	fx.rt.mu.Unlock()
	if !workspaceSurvives {
		t.Fatal("an operational verification failure destroyed the completed workspace")
	}
	fail = false
	res, err := fx.recover(t, hs.RunID, hs)
	if err != nil {
		t.Fatalf("retried Recover = %v, want adoption", err)
	}
	if res.Outcome != RecoveryExported {
		t.Fatalf("retried Outcome = %q (loss cause %q), want exported", res.Outcome, res.LossCause)
	}
	fx.wantClosed(t, hs.RunID, HandoffCompleted)
}

func TestRecoverLeasedLaterWindowNeverReleased(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testLeasedHandoffSpec()
	rec := fx.openRecord(t, hs)
	laterAcquired := rec.OpenedAt.Add(30 * time.Minute)
	rec.Lease.Fence = 7
	rec.OpenedAt = laterAcquired.Add(30 * time.Minute)
	fx.j.put(rec)
	fx.l.lease = domain.AuthStoreMutationLease{
		AuthIdentityID: rec.Lease.AuthIdentityID, Holder: rec.Lease.Holder, Fence: 7,
		AcquiredAt: laterAcquired,
		ExpiresAt:  laterAcquired.Add(100 * time.Hour),
	}

	res, err := fx.recover(t, hs.RunID, hs)
	if err != nil {
		t.Fatalf("Recover = %v, want committed loss", err)
	}
	if res.Outcome != RecoveryLoss {
		t.Fatalf("Outcome = %q, want loss", res.Outcome)
	}
	if fx.rt.callIndex("lease-release "+string(rec.Lease.AuthIdentityID)) != -1 {
		t.Fatal("recovery released a window acquired after its own record opened")
	}
	fx.wantClosed(t, hs.RunID, HandoffLoss)
}

func TestRecoverLeasedIncoherentRowFailsClosed(t *testing.T) {
	t.Parallel()
	rows := map[string]domain.AuthStoreMutationLease{
		"malformed": {
			AuthIdentityID: "identity-fixture", Holder: "holder-fixture", Fence: 1,
			ExpiresAt: time.Date(2026, 7, 1, 13, 0, 0, 0, time.UTC),
		},
		"other-identity": {
			AuthIdentityID: "other-identity", Holder: "holder-fixture", Fence: 1,
			AcquiredAt: time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC),
			ExpiresAt:  time.Date(2026, 7, 1, 13, 0, 0, 0, time.UTC),
		},
	}
	for name, row := range rows {
		t.Run(name, func(t *testing.T) {
			fx := newRecoveryFixture(t)
			hs := testLeasedHandoffSpec()
			rec := fx.openRecord(t, hs)
			fx.l.lease = row

			if _, err := fx.recover(t, hs.RunID, hs); err == nil {
				t.Fatal("Recover accepted an incoherent lease row")
			}
			if fx.rt.callIndex("lease-release "+string(rec.Lease.AuthIdentityID)) != -1 {
				t.Fatal("recovery released over an incoherent lease row")
			}
			fx.wantOpen(t, hs.RunID)
		})
	}
}

func TestRecoverMismatchedObservedBaseRefused(t *testing.T) {
	t.Parallel()
	t.Run("seeded record with a different base", func(t *testing.T) {
		fx := newRecoveryFixture(t)
		hs := testHandoffSpec()
		hs.Seed = WorkspaceSeed{Mode: SeedBaseCheckout, SourceDir: "/tmp/seed-fixture", Base: testBaseRevision()}
		rec := fx.openRecord(t, hs)
		rec.WriterComplete = true
		rec.ObservedBaseSHA = strings.Repeat("77", 20)
		fx.j.put(rec)
		if _, err := fx.recover(t, hs.RunID, hs); !errors.Is(err, ErrInvalidJournalRecord) {
			t.Fatalf("Recover = %v, want invalid-record refusal", err)
		}
		fx.wantOpen(t, hs.RunID)
	})
	t.Run("blank-seed record with an injected base", func(t *testing.T) {
		fx := newRecoveryFixture(t)
		hs := testHandoffSpec()
		rec := fx.openRecord(t, hs)
		rec.ObservedBaseSHA = strings.Repeat("77", 20)
		fx.j.put(rec)
		if _, err := fx.recover(t, hs.RunID, hs); !errors.Is(err, ErrInvalidJournalRecord) {
			t.Fatalf("Recover = %v, want invalid-record refusal", err)
		}
		fx.wantOpen(t, hs.RunID)
	})
}

func TestRecoverWriterSurvivorContradictsCompletionClaim(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testHandoffSpec()
	fx.openRecord(t, hs)
	if err := fx.j.MarkWriterComplete(context.Background(), hs.RunID); err != nil {
		t.Fatal(err)
	}
	names := namesFor(hs.RunID)
	labels := fx.runLabels(hs.RunID)
	fx.worldVolume(t, names.Workspace, labels)
	fx.worldContainer(t, ContainerSpec{
		Size: testContainerSize,
		Name: names.Agent, Image: hs.Agent.Image, Command: hs.Agent.Command, Labels: labels,
	}, false)

	_, err := fx.recover(t, hs.RunID, hs)
	wantCheckFailure(t, err, CheckRecovery)
	fx.wantOpen(t, hs.RunID)
	fx.rt.mu.Lock()
	_, agentSurvives := fx.rt.ctrs[names.Agent]
	_, workspaceSurvives := fx.rt.vols[names.Workspace]
	fx.rt.mu.Unlock()
	if !agentSurvives || !workspaceSurvives {
		t.Fatal("a contradictory-record refusal must not destroy anything")
	}
}

func TestRecoverTokenOrphanBlocksLeaseRelease(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testLeasedHandoffSpec()
	rec := fx.openRecord(t, hs)
	fx.l.lease = domain.AuthStoreMutationLease{
		AuthIdentityID: rec.Lease.AuthIdentityID, Holder: rec.Lease.Holder, Fence: rec.Lease.Fence,
		AcquiredAt: rec.OpenedAt.Add(-time.Hour), ExpiresAt: rec.OpenedAt.Add(100 * time.Hour),
	}
	fx.worldVolume(t, "stray-detached-volume", fx.runLabels(hs.RunID))

	_, err := fx.recover(t, hs.RunID, hs)
	wantCheckFailure(t, err, CheckRecovery)
	fx.wantOpen(t, hs.RunID)
	if fx.rt.callIndex("lease-release "+string(rec.Lease.AuthIdentityID)) != -1 {
		t.Fatal("lease released before the full-token audit proved absence")
	}
	if fx.l.released {
		t.Fatal("lease released despite the surviving token orphan")
	}
}

func TestRecoverLeasedReleasesAfterCleanAudit(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testLeasedHandoffSpec()
	rec := fx.openRecord(t, hs)
	fx.l.lease = domain.AuthStoreMutationLease{
		AuthIdentityID: rec.Lease.AuthIdentityID, Holder: rec.Lease.Holder, Fence: rec.Lease.Fence,
		AcquiredAt: rec.OpenedAt.Add(-time.Hour), ExpiresAt: rec.OpenedAt.Add(100 * time.Hour),
	}

	res, err := fx.recover(t, hs.RunID, hs)
	if err != nil {
		t.Fatalf("Recover = %v, want committed loss", err)
	}
	if res.Outcome != RecoveryLoss {
		t.Fatalf("Outcome = %q, want loss", res.Outcome)
	}
	if !fx.l.released {
		t.Fatal("lease was not released after the clean audit")
	}
	fx.wantClosed(t, hs.RunID, HandoffLoss)
}

func TestRecoverRefusesAStateFreeRecordCarryingClaudeLaunchBindings(t *testing.T) {
	t.Parallel()
	for name, mark := range map[string]func(*recoveryFixture, string) error{
		"state": func(fx *recoveryFixture, runID string) error {
			return fx.j.MarkStatePrepared(context.Background(), runID, journalClaimsState())
		},
		"instructions": func(fx *recoveryFixture, runID string) error {
			return fx.j.MarkInstructionsPrepared(context.Background(), runID, *testJournalInstructions())
		},
	} {
		fx := newRecoveryFixture(t)
		hs := testHandoffSpec()
		fx.openRecord(t, hs)
		if err := mark(fx, hs.RunID); err != nil {
			t.Fatal(err)
		}
		if _, err := fx.recover(t, hs.RunID, hs); !errors.Is(err, ErrInvalidJournalRecord) {
			t.Errorf("%s: Recover = %v, want ErrInvalidJournalRecord for a state-free spec", name, err)
		}
	}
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

func TestRecoverRemovesItsHostScratchWhenItErrorsRetryably(t *testing.T) {
	fx := newRecoveryFixture(t)
	scratch := t.TempDir()
	fx.cfg.ScratchParent = scratch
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
