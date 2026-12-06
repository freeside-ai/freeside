package ward

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func journalClaimsOpenRecord() HandoffJournalRecord {
	r := testJournalRecord()
	r.WriterComplete = false
	r.ExportDir = ""
	r.Outcome = nil
	r.Lease = nil
	return r
}

func journalClaimsState() HandoffJournalState {
	return HandoffJournalState{
		ConfigRootFingerprint:     "config-root-fingerprint",
		ContinuityFingerprint:     "continuity-fingerprint",
		SessionScratchFingerprint: "session-scratch-fingerprint",
		ConfigRootTarget:          ClaudeConfigRootTarget,
		ContinuityTarget:          ClaudeContinuityTarget,
		SessionScratchTarget:      ClaudeSessionScratchTarget,
		ConfigRootReadOnly:        true,
		ConfigRootDigest:          strings.Repeat("a1", 32),
		ContinuityDigest:          strings.Repeat("b2", 32),
		SessionScratchDigest:      strings.Repeat("c3", 32),
	}
}

func journalClaimsReadHold() *HandoffJournalReadHold {
	return &HandoffJournalReadHold{
		AuthIdentityID: "identity-fixture",
		Holder:         "holder-fixture",
		AcquiredAt:     time.Date(2026, 7, 1, 11, 0, 0, 0, time.UTC),
		ExpiresAt:      time.Date(2026, 7, 2, 12, 0, 0, 0, time.UTC),
	}
}

func journalClaimsOutcome(o HandoffJournalOutcome) *HandoffJournalOutcome {
	return &o
}

func journalClaimsStatus(s int) *int {
	return &s
}

func journalClaimsWantValidity(t *testing.T, name string, r HandoffJournalRecord, valid bool) {
	t.Helper()
	err := r.Validate()
	if valid && err != nil {
		t.Errorf("%s: Validate() = %v, want nil", name, err)
	}
	if !valid && !errors.Is(err, ErrInvalidJournalRecord) {
		t.Errorf("%s: Validate() = %v, want ErrInvalidJournalRecord", name, err)
	}
}

func TestAllHandoffJournalOutcomesListsExactlyTheFourValidOutcomes(t *testing.T) {
	t.Parallel()
	want := []HandoffJournalOutcome{HandoffCompleted, HandoffCanceled, HandoffFailed, HandoffLoss}
	if len(AllHandoffJournalOutcomes) != len(want) {
		t.Fatalf("AllHandoffJournalOutcomes = %v, want %v", AllHandoffJournalOutcomes, want)
	}
	for i, outcome := range want {
		if AllHandoffJournalOutcomes[i] != outcome || !outcome.valid() {
			t.Errorf("outcome %d = %q (valid %t), want the valid %q",
				i, AllHandoffJournalOutcomes[i], AllHandoffJournalOutcomes[i].valid(), outcome)
		}
	}
}

func TestValidateRefusesACanceledCloseWithoutIntentAndIntentClosedAnyOtherWay(t *testing.T) {
	t.Parallel()
	canceledWithoutIntent := journalClaimsOpenRecord()
	canceledWithoutIntent.Outcome = journalClaimsOutcome(HandoffCanceled)
	journalClaimsWantValidity(t, "canceled without intent", canceledWithoutIntent, false)

	intentClosedAsLoss := journalClaimsOpenRecord()
	intentClosedAsLoss.CancellationRequested = true
	intentClosedAsLoss.Outcome = journalClaimsOutcome(HandoffLoss)
	journalClaimsWantValidity(t, "intent closed as loss", intentClosedAsLoss, false)

	intentClosedAsFailed := journalClaimsOpenRecord()
	intentClosedAsFailed.CancellationRequested = true
	intentClosedAsFailed.WriterFailureStatus = journalClaimsStatus(143)
	intentClosedAsFailed.Outcome = journalClaimsOutcome(HandoffFailed)
	journalClaimsWantValidity(t, "intent closed as failed", intentClosedAsFailed, false)

	canceled := journalClaimsOpenRecord()
	canceled.CancellationRequested = true
	canceled.Outcome = journalClaimsOutcome(HandoffCanceled)
	journalClaimsWantValidity(t, "canceled with intent", canceled, true)

	openWithIntent := journalClaimsOpenRecord()
	openWithIntent.CancellationRequested = true
	journalClaimsWantValidity(t, "open with intent", openWithIntent, true)
}

func TestValidateRefusesAWriterStatusOutsideOneTo255OrBesideWriterComplete(t *testing.T) {
	t.Parallel()
	for _, status := range []int{0, -1, 256} {
		r := journalClaimsOpenRecord()
		r.WriterFailureStatus = journalClaimsStatus(status)
		journalClaimsWantValidity(t, "status out of range", r, false)
	}
	for _, status := range []int{1, 255} {
		r := journalClaimsOpenRecord()
		r.WriterFailureStatus = journalClaimsStatus(status)
		journalClaimsWantValidity(t, "status in range", r, true)
	}
	completeAndFailed := journalClaimsOpenRecord()
	completeAndFailed.WriterComplete = true
	completeAndFailed.WriterFailureStatus = journalClaimsStatus(1)
	journalClaimsWantValidity(t, "complete and failed", completeAndFailed, false)
}

func TestValidateAcceptsFailureEvidenceOnlyAsOneDispositionOfARecordedFailure(t *testing.T) {
	t.Parallel()
	digest := "sha256:" + strings.Repeat("ef", 32)
	for name, tc := range map[string]struct {
		status      *int
		digest      string
		unavailable bool
		valid       bool
	}{
		"digest without a failure":      {nil, digest, false, false},
		"unavailable without a failure": {nil, "", true, false},
		"digest and unavailable":        {journalClaimsStatus(1), digest, true, false},
		"malformed digest":              {journalClaimsStatus(1), "ef", false, false},
		"failure with digest":           {journalClaimsStatus(1), digest, false, true},
		"failure with unavailable":      {journalClaimsStatus(1), "", true, true},
	} {
		r := journalClaimsOpenRecord()
		r.WriterFailureStatus = tc.status
		r.FailureEvidenceDigest = tc.digest
		r.FailureEvidenceUnavailable = tc.unavailable
		journalClaimsWantValidity(t, name, r, tc.valid)
	}
}

func TestValidateRefusesAStateBindingWithAHalfPairOrTheWrongMountTopology(t *testing.T) {
	t.Parallel()
	valid := journalClaimsOpenRecord()
	state := journalClaimsState()
	valid.State = &state
	journalClaimsWantValidity(t, "clean state", valid, true)

	withInputs := journalClaimsState()
	withInputs.PromptFingerprint = "prompt-fingerprint"
	withInputs.PromptDigest = strings.Repeat("d4", 32)
	withInputs.InputsFingerprint = "inputs-fingerprint"
	withInputs.InputsDigest = strings.Repeat("e5", 32)
	withInputsRecord := journalClaimsOpenRecord()
	withInputsRecord.State = &withInputs
	journalClaimsWantValidity(t, "prompt and inputs bound", withInputsRecord, true)

	for name, mutate := range map[string]func(*HandoffJournalState){
		"prompt fingerprint without digest": func(s *HandoffJournalState) { s.PromptFingerprint = "prompt-fingerprint" },
		"prompt digest without fingerprint": func(s *HandoffJournalState) { s.PromptDigest = strings.Repeat("d4", 32) },
		"inputs fingerprint without digest": func(s *HandoffJournalState) { s.InputsFingerprint = "inputs-fingerprint" },
		"inputs digest without fingerprint": func(s *HandoffJournalState) { s.InputsDigest = strings.Repeat("e5", 32) },
		"missing continuity fingerprint":    func(s *HandoffJournalState) { s.ContinuityFingerprint = "" },
		"config root at another target":     func(s *HandoffJournalState) { s.ConfigRootTarget = "/elsewhere" },
		"writable config root":              func(s *HandoffJournalState) { s.ConfigRootReadOnly = false },
		"read-only continuity":              func(s *HandoffJournalState) { s.ContinuityReadOnly = true },
		"read-only session scratch":         func(s *HandoffJournalState) { s.SessionScratchReadOnly = true },
		"malformed manifest digest":         func(s *HandoffJournalState) { s.SessionScratchDigest = "c3" },
	} {
		s := journalClaimsState()
		mutate(&s)
		r := journalClaimsOpenRecord()
		r.State = &s
		journalClaimsWantValidity(t, name, r, false)
	}
}

func TestValidateRefusesALeaseBesideAReadHoldAndAReadHoldWithoutIdentityOrWindow(t *testing.T) {
	t.Parallel()
	readHeld := journalClaimsOpenRecord()
	readHeld.ReadHold = journalClaimsReadHold()
	journalClaimsWantValidity(t, "read hold alone", readHeld, true)

	both := testJournalRecord()
	both.ReadHold = journalClaimsReadHold()
	journalClaimsWantValidity(t, "lease and read hold", both, false)

	for name, mutate := range map[string]func(*HandoffJournalReadHold){
		"no identity":             func(h *HandoffJournalReadHold) { h.AuthIdentityID = "" },
		"no holder":               func(h *HandoffJournalReadHold) { h.Holder = "" },
		"no acquisition":          func(h *HandoffJournalReadHold) { h.AcquiredAt = time.Time{} },
		"expiry at acquiring":     func(h *HandoffJournalReadHold) { h.ExpiresAt = h.AcquiredAt },
		"expiry before acquiring": func(h *HandoffJournalReadHold) { h.ExpiresAt = h.AcquiredAt.Add(-time.Second) },
	} {
		r := journalClaimsOpenRecord()
		r.ReadHold = journalClaimsReadHold()
		mutate(r.ReadHold)
		journalClaimsWantValidity(t, name, r, false)
	}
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

func TestRecoverNamesAJournaledMemoryLimitKillOnlyForARecordedFailure(t *testing.T) {
	t.Parallel()
	fx := newRecoveryFixture(t)
	hs := testHandoffSpec()
	fx.openRecord(t, hs)
	ctx := context.Background()
	if err := fx.j.MarkWriterMemoryLimitKill(ctx, hs.RunID); err != nil {
		t.Fatal(err)
	}
	if err := fx.j.Close(ctx, hs.RunID, HandoffLoss); err != nil {
		t.Fatal(err)
	}

	res, err := fx.recover(t, hs.RunID, hs)
	if err != nil {
		t.Fatalf("Recover = %v, want the recorded loss", err)
	}
	if res.Outcome != RecoveryLoss || res.MemoryLimitKill {
		t.Fatalf("result = %+v, want a loss that names no memory-limit kill", res)
	}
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
