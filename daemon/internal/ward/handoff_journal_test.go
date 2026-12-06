package ward

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestHandoffJournalsCancellationBeforeStoppingWriter(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	j := fx.journalled()
	hs := testHandoffSpec()
	names := namesFor(hs.RunID)
	fx.rt.runningInspects[names.Agent] = 100
	ctx, cancel := context.WithCancel(context.Background())
	fx.rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
		if id == names.Agent && rep.State == StateRunning {
			cancel()
		}
		return rep, nil
	}

	backend := fx.backend(t)
	_, err := backend.Handoff(ctx, hs)
	if !errors.Is(err, ErrHandoffCanceled) {
		t.Fatalf("Handoff = %v, want ErrHandoffCanceled", err)
	}
	rec := j.snapshot(hs.RunID)
	if rec == nil || !rec.CancellationRequested ||
		rec.Outcome == nil || *rec.Outcome != HandoffCanceled {
		t.Fatalf("record = %+v, want durable canceled outcome", rec)
	}
	if rec.WriterComplete || rec.ExportDir != "" {
		t.Fatalf("cancellation released an export: writer_complete=%v export_dir=%q", rec.WriterComplete, rec.ExportDir)
	}
	if err := backend.RequestCancellation(context.Background(), hs.RunID); err != nil {
		t.Fatalf("repeat cancellation of closed canceled journal: %v", err)
	}
	mark := fx.rt.callIndex("journal-cancellation-requested " + hs.RunID)
	stop := fx.rt.callIndex("stop-container " + names.Agent)
	if mark == -1 || stop == -1 || mark > stop {
		t.Fatalf("cancellation mark=%d stop=%d, want durable mark before stop", mark, stop)
	}
	fx.assertReaped(t)
	if err := backend.HandoffQuiescent(context.Background(), hs.RunID); err != nil {
		t.Fatalf("fresh absence audit: %v", err)
	}
	recovered, err := backend.Recover(context.Background(), hs.RunID, hs)
	if err != nil || recovered.Outcome != RecoveryCanceled {
		t.Fatalf("reopen canceled journal = %+v, %v", recovered, err)
	}
	if fx.rt.callIndex("start-container "+names.Agent) == -1 {
		t.Fatal("fixture did not start a writer")
	}
	loss := HandoffLoss
	rec.CancellationRequested = false
	rec.Outcome = &loss
	j.put(*rec)
	if err := backend.RequestCancellation(context.Background(), hs.RunID); err == nil {
		t.Fatal("closed non-canceled journal acquired cancellation intent")
	}
}

func TestHandoffQuiescentRequiresFreshOwnedAbsence(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	j := fx.journalled()
	hs := testHandoffSpec()
	names := namesFor(hs.RunID)
	fx.rt.runningInspects[names.Agent] = 100
	ctx, cancel := context.WithCancel(context.Background())
	fx.rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
		if id == names.Agent && rep.State == StateRunning {
			cancel()
		}
		return rep, nil
	}
	backend := fx.backend(t)
	if _, err := backend.Handoff(ctx, hs); !errors.Is(err, ErrHandoffCanceled) {
		t.Fatalf("canceled handoff = %v", err)
	}
	owner := Label{Key: ownershipLabelKey, Value: j.snapshot(hs.RunID).OwnershipToken}

	fx.rt.ctrs["relocated-owned"] = &fakeCtr{spec: ContainerSpec{Labels: []Label{owner}}, stopped: true}
	if err := backend.HandoffQuiescent(context.Background(), hs.RunID); err == nil {
		t.Fatal("surviving owned container passed absence audit")
	}
	delete(fx.rt.ctrs, "relocated-owned")
	fx.rt.onListContainers = func([]ContainerSummary) ([]ContainerSummary, error) {
		return nil, errors.New("fixture runtime listing unavailable")
	}
	if err := backend.HandoffQuiescent(context.Background(), hs.RunID); err == nil {
		t.Fatal("unavailable runtime listing passed absence audit")
	}
	fx.rt.onListContainers = func(list []ContainerSummary) ([]ContainerSummary, error) {
		return append(list, ContainerSummary{ID: "unobserved"}), nil
	}
	if err := backend.HandoffQuiescent(context.Background(), hs.RunID); err == nil {
		t.Fatal("unobservable runtime row passed absence audit")
	}
	fx.rt.onListContainers = nil
	if err := backend.HandoffQuiescent(context.Background(), hs.RunID); err != nil {
		t.Fatalf("fresh retry after repaired observation: %v", err)
	}
}

func TestCancellationJournalFailureStillReapsWriter(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	j := fx.journalled()
	inject := errors.New("fixture: cancellation journal unavailable")
	j.failCancellation = inject
	hs, leaser := fx.leased(t)
	names := namesFor(hs.RunID)
	fx.rt.runningInspects[names.Agent] = 100
	ctx, cancel := context.WithCancel(context.Background())
	fx.rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
		if id == names.Agent && rep.State == StateRunning {
			cancel()
		}
		return rep, nil
	}

	backend := fx.backend(t)
	_, err := backend.Handoff(ctx, hs)
	if !errors.Is(err, inject) {
		t.Fatalf("Handoff = %v, want cancellation journal failure", err)
	}
	rec := j.snapshot(hs.RunID)
	if rec == nil || rec.CancellationRequested || rec.Outcome != nil {
		t.Fatalf("record = %+v, want open without unearned cancellation", rec)
	}
	if fx.rt.callIndex("stop-container "+names.Agent) == -1 {
		t.Fatal("writer was not stopped after cancellation journaling failed")
	}
	if !leaser.released {
		t.Fatal("writer was reaped without releasing its mutation lease")
	}
	fx.assertReaped(t)

	recovered, err := backend.Recover(context.Background(), hs.RunID, hs)
	if err != nil {
		t.Fatalf("Recover reaped open record: %v", err)
	}
	if recovered.Outcome != RecoveryLoss {
		t.Fatalf("recovery outcome = %q, want loss", recovered.Outcome)
	}
	rec = j.snapshot(hs.RunID)
	if rec == nil || rec.Outcome == nil || *rec.Outcome != HandoffLoss {
		t.Fatalf("recovered record = %+v, want durable loss", rec)
	}
}

func (fx *handoffFixture) journalled() *fakeJournal {
	j := newFakeJournal()
	j.rt = fx.rt
	fx.cfg.Journal = j
	return j
}

func TestHandoffJournalledSuccess(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	j := fx.journalled()
	hs, _ := fx.leased(t)
	hs.Seed = fx.seed(t).Seed
	names := namesFor(hs.RunID)

	res, err := fx.runSpec(t, hs)
	if err != nil {
		t.Fatalf("Handoff = %v, want success", err)
	}

	begin := fx.rt.callIndex("journal-begin-leased " + hs.RunID)
	firstObject := fx.rt.callIndex("create-volume " + names.Workspace)
	writerComplete := fx.rt.callIndex("journal-writer-complete " + hs.RunID)
	writerDelete := fx.rt.callIndex("delete-container " + names.Agent)
	switch {
	case begin == -1 || firstObject == -1:
		t.Fatalf("begin=%d createVolume=%d; both must happen", begin, firstObject)
	case begin > firstObject:
		t.Errorf("journal begin at %d, after the first runtime object at %d", begin, firstObject)
	case writerComplete == -1 || writerComplete < writerDelete:
		t.Errorf("writer-complete at %d, want after the writer delete at %d", writerComplete, writerDelete)
	}

	rec := j.snapshot(hs.RunID)
	if rec == nil {
		t.Fatal("no journal record")
	}
	if rec.OwnershipToken == "" || !ownershipTokenPattern.MatchString(rec.OwnershipToken) {
		t.Errorf("record ownership token %q is not the minted token shape", rec.OwnershipToken)
	}
	wantDigest, err := specDigest(hs)
	if err != nil {
		t.Fatal(err)
	}
	if rec.SpecDigest != wantDigest {
		t.Error("record spec digest does not bind to the run's spec")
	}
	if rec.ObservedBaseSHA != res.Workspace.ObservedBaseSHA || rec.ObservedBaseSHA == "" {
		t.Errorf("record observed base %q, want the attested %q", rec.ObservedBaseSHA, res.Workspace.ObservedBaseSHA)
	}
	if rec.CredentialPreDigest != res.AuthStore.PreDigest || rec.CredentialPreDigest == "" {
		t.Errorf("record credential pre-digest %q, want the attested %q", rec.CredentialPreDigest, res.AuthStore.PreDigest)
	}
	if !rec.WriterComplete {
		t.Error("record does not carry writer-complete")
	}
	if rec.Lease == nil || rec.Lease.AuthIdentityID != "identity-fixture" || rec.Lease.Fence != 1 {
		t.Errorf("record lease = %+v, want the acquired lease reference", rec.Lease)
	}
	if rec.Outcome == nil || *rec.Outcome != HandoffCompleted {
		t.Errorf("record outcome = %v, want completed", rec.Outcome)
	}
	if rec.ExportDir != res.ExportDir || rec.ExportDir == "" {
		t.Errorf("record export dir %q, want the released %q", rec.ExportDir, res.ExportDir)
	}
	fx.assertReaped(t)
}

func TestHandoffLeasedJournalOpenIsAtomicAtTheKillBoundary(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	j := fx.journalled()
	hs, l := fx.leased(t)
	var (
		observed      bool
		recordVisible bool
		leaseVisible  bool
	)
	j.onCall = func(call string) {
		if call != "journal-begin-leased "+hs.RunID {
			return
		}
		observed = true
		_, recordVisible = j.records[hs.RunID]
		leaseVisible = l.lease.AuthIdentityID != ""
	}

	if _, err := fx.runSpec(t, hs); err != nil {
		t.Fatalf("Handoff = %v, want success", err)
	}
	if !observed {
		t.Fatal("atomic begin boundary was not observed")
	}
	if recordVisible || leaseVisible {
		t.Fatalf("pre-commit state: record=%v lease=%v, want neither visible", recordVisible, leaseVisible)
	}
}

func TestHandoffJournalledFailureClosesLoss(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	j := fx.journalled()
	hs := testHandoffSpec()
	names := namesFor(hs.RunID)
	fx.rt.onStart = func(id string) error {
		if id == names.Agent {
			return errors.New("fixture: start refused")
		}
		return nil
	}

	_, err := fx.runSpec(t, hs)
	if err == nil {
		t.Fatal("Handoff succeeded; fixture meant to fail the writer start")
	}
	rec := j.snapshot(hs.RunID)
	if rec == nil || rec.Outcome == nil || *rec.Outcome != HandoffLoss {
		t.Fatalf("record = %+v, want closed as loss", rec)
	}
	if rec.WriterComplete {
		t.Error("record carries writer-complete for a writer that never ran")
	}
	fx.assertReaped(t)
}

func TestHandoffJournalledWriterFailureClosesFailed(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	j := fx.journalled()
	hs := testHandoffSpec()
	hs.Agent.OutcomeMarkerPath = fx.cfg.WorkspaceTarget + "/.freeside/evidence/writer-outcome"
	hs.Agent.Command = []string{
		"sh", "-c", "printf '%s 7\\n' " + WriterNoncePlaceholder + " > " + hs.Agent.OutcomeMarkerPath,
	}
	fx.rt.writerStatus = 7
	names := namesFor(hs.RunID)

	_, err := fx.runSpec(t, hs)
	if !errors.Is(err, ErrWriterFailed) {
		t.Fatalf("Handoff error = %v, want ErrWriterFailed", err)
	}
	rec := j.snapshot(hs.RunID)
	if rec == nil || rec.WriterFailureStatus == nil || *rec.WriterFailureStatus != 7 {
		t.Fatalf("record = %+v, want durable writer status 7", rec)
	}
	if rec.WriterComplete {
		t.Error("failed writer carries writer-complete")
	}
	if rec.Outcome == nil || *rec.Outcome != HandoffFailed {
		t.Fatalf("record outcome = %v, want failed", rec.Outcome)
	}
	if failed := fx.rt.callIndex("journal-writer-failed " + hs.RunID); failed == -1 {
		t.Fatal("writer failure was not journalled")
	} else if deleted := fx.rt.callIndex("delete-volume " + names.Workspace); deleted != -1 && failed > deleted {
		t.Errorf("writer failure journalled at %d after workspace deletion at %d", failed, deleted)
	}
	if fx.rt.callIndex("create-container "+names.Exporter) != -1 {
		t.Error("exporter ran for a failed writer")
	}
	fx.assertReaped(t)
}

func TestHandoffJournalledTeardownFailureLeavesOpen(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	j := fx.journalled()
	hs := testHandoffSpec()
	names := namesFor(hs.RunID)
	started := false
	fx.rt.onStart = func(id string) error {
		if id == names.Agent {
			started = true
		}
		return nil
	}
	fx.rt.onStop = func(id string) error {
		if id == names.Agent {
			return errors.New("fixture: stop refused")
		}
		return nil
	}
	fx.rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
		if id == names.Agent && started {
			rep.State = StateRunning
		}
		return rep, nil
	}
	fx.rt.onDeleteContainer = func(id string) (bool, error) {
		if id == names.Agent {
			return true, nil
		}
		return false, nil
	}

	_, err := fx.runSpec(t, hs)
	if err == nil {
		t.Fatal("Handoff succeeded; fixture meant to fail teardown")
	}
	rec := j.snapshot(hs.RunID)
	if rec == nil || rec.Outcome != nil {
		t.Fatalf("record = %+v, want open (absence unproven)", rec)
	}
}

func TestHandoffJournalBeginFailureRefusesRun(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	j := fx.journalled()
	inject := errors.New("fixture: journal unavailable")
	j.failBegin = inject
	names := namesFor(testHandoffSpec().RunID)

	_, err := fx.run(t)
	if !errors.Is(err, inject) {
		t.Fatalf("Handoff error = %v, want the journal failure", err)
	}
	if fx.rt.callIndex("create-volume "+names.Workspace) != -1 {
		t.Error("workspace volume was created despite the journal refusal")
	}
}

func TestHandoffJournalMarkFailureFailsRun(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	j := fx.journalled()
	inject := errors.New("fixture: journal write failed")
	j.failMark = inject
	names := namesFor(testHandoffSpec().RunID)

	_, err := fx.run(t)
	if !errors.Is(err, inject) {
		t.Fatalf("Handoff error = %v, want the journal failure", err)
	}
	if fx.rt.callIndex("create-container "+names.Exporter) != -1 {
		t.Error("exporter ran despite the failed writer-complete mark")
	}
	fx.assertReaped(t)
}

//nolint:paralleltest // Serial: fx.isolateScratch redirects the host temp dir with t.Setenv("TMPDIR")
func TestHandoffJournalCloseFailureVoidsDelivery(t *testing.T) {
	fx := newHandoffFixture(t)
	j := fx.journalled()
	inject := errors.New("fixture: journal close failed")
	j.failClose = inject
	fx.isolateScratch(t)

	res, err := fx.run(t)
	if !errors.Is(err, inject) {
		t.Fatalf("Handoff error = %v, want the journal failure", err)
	}
	if res != nil {
		t.Fatal("close failure still delivered a result")
	}
	for _, d := range fx.scratchDirs(t, testHandoffSpec().RunID) {
		t.Errorf("leftover handoff temp dir after voided delivery: %s", d)
	}
	fx.assertReaped(t)
}

func TestHandoffJournalledBlankSeedNonLeasedMarks(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	j := fx.journalled()

	if _, err := fx.run(t); err != nil {
		t.Fatalf("Handoff = %v, want success", err)
	}
	hs := testHandoffSpec()
	rec := j.snapshot(hs.RunID)
	if rec == nil {
		t.Fatal("no journal record")
	}
	if rec.ObservedBaseSHA != "" || rec.CredentialPreDigest != "" || rec.Lease != nil {
		t.Errorf("record = %+v, want no seed, credential, or lease marks", rec)
	}
	if !rec.WriterComplete || rec.Outcome == nil || *rec.Outcome != HandoffCompleted {
		t.Errorf("record = %+v, want writer-complete and completed", rec)
	}
	for _, c := range j.calls {
		if strings.HasPrefix(c, "journal-seed-observed") || strings.HasPrefix(c, "journal-cred-observed") {
			t.Errorf("unexpected journal call %q on a blank-seed non-leased run", c)
		}
	}
}

func TestHandoffJournallessUnchanged(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	if _, err := fx.run(t); err != nil {
		t.Fatalf("Handoff = %v, want success", err)
	}
	for _, c := range fx.rt.calls {
		if strings.HasPrefix(c, "journal-") {
			t.Errorf("journalless run recorded journal call %q", c)
		}
	}
	fx.assertReaped(t)
}

func TestHandoffJournalledShortWindowReleasedClosesLossNotRecoverOnly(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	j := fx.journalled()
	hs, l := fx.leased(t)
	l.onAcquire = func(id domain.AuthIdentityID, holder domain.InvocationID, now, _ time.Time) (domain.AuthStoreMutationLease, error) {
		l.lease = domain.AuthStoreMutationLease{
			AuthIdentityID: id, Holder: holder, Fence: 1,
			AcquiredAt: now, ExpiresAt: now.Add(time.Second),
		}
		return l.lease, nil
	}

	_, err := fx.runSpec(t, hs)
	wantCheckFailure(t, err, CheckAuthStoreMutationLease)
	if !l.released {
		t.Fatal("the refused short window was never released")
	}
	rec := j.snapshot(hs.RunID)
	if rec == nil || rec.Outcome == nil || *rec.Outcome != HandoffLoss {
		t.Fatalf("record = %+v, want closed as loss once the short window was released", rec)
	}
}

func TestHandoffWriterFailureMarksJournalOnceAndReaps(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	j := fx.journalled()
	hs, leaser := fx.leased(t)
	hs.Agent.OutcomeMarkerPath = fx.cfg.WorkspaceTarget + "/.freeside/evidence/writer-outcome"
	hs.Agent.Command = []string{
		"sh", "-c", "printf '%s 7\\n' " + WriterNoncePlaceholder + " > " + hs.Agent.OutcomeMarkerPath,
	}
	fx.rt.writerStatus = 7

	inject := errors.New("fixture: second writer-failure mark failed")
	markCalls := 0
	j.onCall = func(call string) {
		if call != "journal-writer-failed "+hs.RunID {
			return
		}
		markCalls++
		if markCalls == 2 {
			j.failMark = inject
		}
	}

	_, err := fx.backend(t).Handoff(context.Background(), hs)
	if !errors.Is(err, ErrWriterFailed) {
		t.Fatalf("Handoff error = %v, want ErrWriterFailed", err)
	}
	if errors.Is(err, inject) {
		t.Fatalf("Handoff error = %v, did not expect second mark failure", err)
	}
	if markCalls != 1 {
		t.Fatalf("MarkWriterFailed calls = %d, want 1", markCalls)
	}
	rec := j.snapshot(hs.RunID)
	if rec == nil || rec.Outcome == nil || *rec.Outcome != HandoffFailed {
		t.Fatalf("record = %+v, want closed HandoffFailed", rec)
	}
	if rec.WriterFailureStatus == nil || *rec.WriterFailureStatus != 7 {
		t.Fatalf("record = %+v, want durable writer status 7", rec)
	}
	if !leaser.released {
		t.Fatal("auth-store lease was not released")
	}
	fx.assertReaped(t)
}

func TestHandoffWriterFailureMarkFailureLeavesRecordAndLeaseToRecovery(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	j := fx.journalled()
	hs, leaser := fx.leased(t)
	hs.Agent.OutcomeMarkerPath = fx.cfg.WorkspaceTarget + "/.freeside/evidence/writer-outcome"
	hs.Agent.Command = []string{
		"sh", "-c", "printf '%s 7\\n' " + WriterNoncePlaceholder + " > " + hs.Agent.OutcomeMarkerPath,
	}
	fx.rt.writerStatus = 7
	names := namesFor(hs.RunID)

	inject := errors.New("fixture: writer-failure mark failed")
	j.onCall = func(call string) {
		if call == "journal-writer-failed "+hs.RunID {
			j.failMark = inject
		}
	}

	backend := fx.backend(t)
	_, err := backend.Handoff(context.Background(), hs)
	if !errors.Is(err, ErrWriterFailed) {
		t.Fatalf("Handoff error = %v, want ErrWriterFailed", err)
	}
	if !errors.Is(err, inject) {
		t.Fatalf("Handoff error = %v, want journal mark error", err)
	}
	rec := j.snapshot(hs.RunID)
	if rec == nil || rec.Outcome != nil || rec.WriterFailureStatus != nil {
		t.Fatalf("record = %+v, want open without outcome or writer failure status", rec)
	}
	if leaser.released {
		t.Fatal("auth-store lease was released while preserving run for recovery")
	}
	if _, ok := fx.rt.vols[names.Workspace]; !ok {
		t.Fatal("workspace volume was removed while preserving run for recovery")
	}
	if _, ok := fx.rt.ctrs[names.WriterObserver]; !ok {
		t.Fatal("writer-outcome observer was removed while preserving run for recovery")
	}

	j.onCall = nil
	j.failMark = nil
	out, err := backend.Recover(context.Background(), hs.RunID, hs)
	if err != nil {
		t.Fatalf("Recover = %v, want nil", err)
	}
	if out.Outcome != RecoveryFailed || out.FailureStatus != 7 {
		t.Fatalf("Recover outcome = %+v, want RecoveryFailed with status 7", out)
	}
	rec = j.snapshot(hs.RunID)
	if rec == nil || rec.Outcome == nil || *rec.Outcome != HandoffFailed {
		t.Fatalf("recovered record = %+v, want closed HandoffFailed", rec)
	}
	if rec.WriterFailureStatus == nil || *rec.WriterFailureStatus != 7 {
		t.Fatalf("recovered record = %+v, want durable writer status 7", rec)
	}
	if !leaser.released {
		t.Fatal("auth-store lease was not released during recovery")
	}
	fx.assertReaped(t)

	next := testLeasedHandoffSpec()
	next.RunID = hs.RunID + "-next"
	next.AuthStoreLease.Holder = hs.AuthStoreLease.Holder + "-next"
	fx.rt.writerStatus = 0
	res, err := backend.Handoff(context.Background(), next)
	if err != nil {
		t.Fatalf("subsequent leased Handoff after recovery = %v, want nil", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(res.ExportDir) })
	fx.assertReaped(t)
}

func journalClaimsWantOnlyIdentityLookups(t *testing.T, calls []string) {
	t.Helper()
	for _, call := range calls {
		if !strings.HasPrefix(call, "identity-volume ") {
			t.Errorf("runtime or leaser saw %q before the refusal; want only identity lookups (calls: %v)", call, calls)
		}
	}
}

type journalClaimsUnatomicJournal struct {
	HandoffJournal
}

func TestLeasedHandoffRefusesAJournalWithoutTheAtomicLeasedOpener(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	j := fx.journalled()
	hs, _ := fx.leased(t)
	fx.cfg.Journal = journalClaimsUnatomicJournal{j}

	_, err := fx.runSpec(t, hs)
	wantCheckFailure(t, err, CheckAuthStoreMutationLease)
	journalClaimsWantOnlyIdentityLookups(t, fx.rt.calls)
	if rec := j.snapshot(hs.RunID); rec != nil {
		t.Errorf("journal opened %+v without the atomic leased opener", rec)
	}
}

func TestReadHeldHandoffRefusesAJournalWithoutTheAtomicReadHeldOpener(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	j := fx.journalled()
	_, l := fx.leased(t)
	fx.cfg.Journal = journalClaimsUnatomicJournal{j}
	hs := testReadHeldHandoffSpec("run-read-unatomic", "inv-a")

	_, err := fx.runSpec(t, hs)
	wantCheckFailure(t, err, CheckAuthStoreMutationLease)
	journalClaimsWantOnlyIdentityLookups(t, fx.rt.calls)
	if n := l.liveReadHolds(); n != 0 {
		t.Errorf("%d read holds live after the refusal, want none", n)
	}
	if rec := j.snapshot(hs.RunID); rec != nil {
		t.Errorf("journal opened %+v without the atomic read-held opener", rec)
	}
}

func TestHandoffJournalsTheInstructionBundleBeforeTheWriterIsCreated(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	j := fx.journalled()
	hs := fx.seed(t)
	hs.Agent.LaunchState = LaunchStateClaudeClean
	names := namesFor(hs.RunID)
	var created bool
	fx.rt.onCreateContainer = func(spec ContainerSpec) error {
		if spec.Name != names.Agent {
			return nil
		}
		created = true
		if rec := j.snapshot(hs.RunID); rec == nil || rec.Instructions == nil {
			t.Errorf("writer created before the instruction bundle was journalled: %+v", rec)
		}
		return nil
	}
	if _, err := fx.runSpec(t, hs); err != nil {
		t.Fatalf("Handoff = %v, want success", err)
	}
	if !created {
		t.Fatal("fixture created no writer")
	}
}

func TestHandoffQuiescentRefusesAnOpenRecord(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testHandoffSpec()
	fx.openRecord(t, hs)
	if err := fx.backend(t).HandoffQuiescent(context.Background(), hs.RunID); !errors.Is(err, ErrInvalidJournalRecord) {
		t.Fatalf("HandoffQuiescent(open) = %v, want ErrInvalidJournalRecord", err)
	}
}
