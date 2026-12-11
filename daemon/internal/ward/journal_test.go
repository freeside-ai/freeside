package ward

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
)

type fakeJournal struct {
	mu      sync.Mutex
	records map[string]*HandoffJournalRecord
	calls   []string
	rt      *fakeRuntime
	onCall  func(call string)
	leaser  *fakeLeaser

	failBegin, failMark, failCancellation, failClose error
	failFailureEvidence                              error
	failGet                                          map[string]error
}

func newFakeJournal() *fakeJournal {
	return &fakeJournal{records: map[string]*HandoffJournalRecord{}}
}

func (j *fakeJournal) recordCall(s string) {
	j.calls = append(j.calls, s)
	if j.rt != nil {
		j.rt.mu.Lock()
		j.rt.calls = append(j.rt.calls, s)
		j.rt.mu.Unlock()
	}
	if j.onCall != nil {
		j.onCall(s)
	}
}

func (j *fakeJournal) snapshot(runID string) *HandoffJournalRecord {
	j.mu.Lock()
	defer j.mu.Unlock()
	rec, ok := j.records[runID]
	if !ok {
		return nil
	}
	cp := *rec
	if rec.Lease != nil {
		lease := *rec.Lease
		cp.Lease = &lease
	}
	if rec.ReadHold != nil {
		hold := *rec.ReadHold
		cp.ReadHold = &hold
	}
	if rec.Outcome != nil {
		outcome := *rec.Outcome
		cp.Outcome = &outcome
	}
	if rec.WriterFailureStatus != nil {
		status := *rec.WriterFailureStatus
		cp.WriterFailureStatus = &status
	}
	if rec.State != nil {
		state := *rec.State
		cp.State = &state
	}
	if rec.Instructions != nil {
		instructions := *rec.Instructions
		cp.Instructions = &instructions
	}
	return &cp
}

func (j *fakeJournal) Get(_ context.Context, runID string) (HandoffJournalRecord, error) {
	j.recordCall("journal-get " + runID)
	j.mu.Lock()
	err := j.failGet[runID]
	j.mu.Unlock()
	if err != nil {
		return HandoffJournalRecord{}, err
	}
	rec := j.snapshot(runID)
	if rec == nil {
		return HandoffJournalRecord{}, ErrJournalRecordNotFound
	}
	return *rec, nil
}

func (j *fakeJournal) put(rec HandoffJournalRecord) {
	j.mu.Lock()
	defer j.mu.Unlock()
	cp := rec
	j.records[rec.RunID] = &cp
}

func (j *fakeJournal) Begin(_ context.Context, rec HandoffJournalRecord) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.recordCall("journal-begin " + rec.RunID)
	if j.failBegin != nil {
		return j.failBegin
	}
	if _, exists := j.records[rec.RunID]; exists {
		return errors.New("fake journal: record already exists for run")
	}
	cp := rec
	j.records[rec.RunID] = &cp
	return nil
}

func (j *fakeJournal) BeginLeased(
	_ context.Context,
	rec HandoffJournalRecord,
	claim AuthStoreLeaseClaim,
	now, expiresAt time.Time,
) (domain.AuthStoreMutationLease, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.recordCall("journal-begin-leased " + rec.RunID)
	if j.failBegin != nil {
		return domain.AuthStoreMutationLease{}, j.failBegin
	}
	if _, exists := j.records[rec.RunID]; exists {
		return domain.AuthStoreMutationLease{}, errors.New("fake journal: record already exists for run")
	}
	if j.leaser == nil {
		return domain.AuthStoreMutationLease{}, errors.New("fake journal: no leaser for atomic begin")
	}
	var (
		lease domain.AuthStoreMutationLease
		err   error
	)
	if j.leaser.onAcquire != nil {
		lease, err = j.leaser.onAcquire(claim.AuthIdentityID, claim.Holder, now, expiresAt)
		if err != nil {
			return domain.AuthStoreMutationLease{}, err
		}
	} else {
		lease = domain.AuthStoreMutationLease{
			AuthIdentityID: claim.AuthIdentityID,
			Holder:         claim.Holder,
			Fence:          1,
			AcquiredAt:     now,
			ExpiresAt:      expiresAt,
		}
	}
	rec.Lease = &HandoffJournalLease{
		AuthIdentityID: lease.AuthIdentityID,
		Holder:         lease.Holder,
		Fence:          lease.Fence,
		AcquiredAt:     lease.AcquiredAt,
		ExpiresAt:      lease.ExpiresAt,
	}
	if err := rec.Validate(); err != nil {
		return domain.AuthStoreMutationLease{}, err
	}
	cp := rec
	j.records[rec.RunID] = &cp
	j.leaser.lease = lease
	return lease, nil
}

func (j *fakeJournal) BeginReadHeld(
	_ context.Context,
	rec HandoffJournalRecord,
	claim AuthStoreLeaseClaim,
	now, expiresAt time.Time,
) (domain.AuthStoreReadHold, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.recordCall("journal-begin-read-held " + rec.RunID)
	if j.failBegin != nil {
		return domain.AuthStoreReadHold{}, j.failBegin
	}
	if _, exists := j.records[rec.RunID]; exists {
		return domain.AuthStoreReadHold{}, errors.New("fake journal: record already exists for run")
	}
	if j.leaser == nil {
		return domain.AuthStoreReadHold{}, errors.New("fake journal: no leaser for atomic begin")
	}
	var (
		hold domain.AuthStoreReadHold
		err  error
	)
	if j.leaser.onAcquireRead != nil {
		hold, err = j.leaser.onAcquireRead(claim.AuthIdentityID, claim.Holder, now, expiresAt)
	} else {
		hold, err = j.leaser.grantRead(claim.AuthIdentityID, claim.Holder, now, expiresAt)
	}
	if err != nil {
		return domain.AuthStoreReadHold{}, err
	}
	rec.ReadHold = &HandoffJournalReadHold{
		AuthIdentityID: hold.AuthIdentityID,
		Holder:         hold.Holder,
		AcquiredAt:     hold.AcquiredAt,
		ExpiresAt:      hold.ExpiresAt,
	}
	if err := rec.Validate(); err != nil {
		return domain.AuthStoreReadHold{}, err
	}
	cp := rec
	j.records[rec.RunID] = &cp
	return hold, nil
}

func (j *fakeJournal) open(runID string) (*HandoffJournalRecord, error) {
	rec, ok := j.records[runID]
	if !ok {
		return nil, errors.New("fake journal: no record for run")
	}
	if rec.Outcome != nil {
		return nil, errors.New("fake journal: record is closed")
	}
	return rec, nil
}

func (j *fakeJournal) MarkSeedObserved(_ context.Context, runID, observedBaseSHA string) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.recordCall("journal-seed-observed " + runID)
	if j.failMark != nil {
		return j.failMark
	}
	rec, err := j.open(runID)
	if err != nil {
		return err
	}
	rec.ObservedBaseSHA = observedBaseSHA
	return nil
}

func (j *fakeJournal) MarkCredentialObserved(_ context.Context, runID, preDigest string) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.recordCall("journal-cred-observed " + runID)
	if j.failMark != nil {
		return j.failMark
	}
	rec, err := j.open(runID)
	if err != nil {
		return err
	}
	rec.CredentialPreDigest = preDigest
	return nil
}

func (j *fakeJournal) MarkStatePrepared(
	_ context.Context,
	runID string,
	state HandoffJournalState,
) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.recordCall("journal-state-prepared " + runID)
	if j.failMark != nil {
		return j.failMark
	}
	rec, err := j.open(runID)
	if err != nil {
		return err
	}
	copied := state
	rec.State = &copied
	return nil
}

func (j *fakeJournal) MarkInstructionsPrepared(
	_ context.Context,
	runID string,
	instructions HandoffJournalInstructions,
) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.recordCall("journal-instructions-prepared " + runID)
	if j.failMark != nil {
		return j.failMark
	}
	rec, err := j.open(runID)
	if err != nil {
		return err
	}
	copied := instructions
	rec.Instructions = &copied
	return nil
}

func (j *fakeJournal) MarkWriterComplete(_ context.Context, runID string) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.recordCall("journal-writer-complete " + runID)
	if j.failMark != nil {
		return j.failMark
	}
	rec, err := j.open(runID)
	if err != nil {
		return err
	}
	rec.WriterComplete = true
	return nil
}

func (j *fakeJournal) MarkCancellationRequested(_ context.Context, runID string) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.recordCall("journal-cancellation-requested " + runID)
	if j.failCancellation != nil {
		return j.failCancellation
	}
	if j.failMark != nil {
		return j.failMark
	}
	rec, err := j.open(runID)
	if err != nil {
		return err
	}
	rec.CancellationRequested = true
	return nil
}

func (j *fakeJournal) MarkFailureEvidence(_ context.Context, runID, digest string, unavailable bool) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.recordCall("journal-failure-evidence " + runID)
	if j.failFailureEvidence != nil {
		return j.failFailureEvidence
	}
	rec, err := j.open(runID)
	if err != nil {
		return err
	}
	if rec.FailureEvidenceDigest != "" || rec.FailureEvidenceUnavailable {
		if rec.FailureEvidenceDigest != digest || rec.FailureEvidenceUnavailable != unavailable {
			return errors.New("failure evidence conflict")
		}
		return nil
	}
	rec.FailureEvidenceDigest, rec.FailureEvidenceUnavailable = digest, unavailable
	return nil
}

func (j *fakeJournal) MarkWriterMemoryLimitKill(_ context.Context, runID string) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.recordCall("journal-writer-memory-limit-kill " + runID)
	if j.failMark != nil {
		return j.failMark
	}
	rec, err := j.open(runID)
	if err != nil {
		return err
	}
	rec.WriterMemoryLimitKill = true
	return nil
}

func (j *fakeJournal) MarkWriterFailed(_ context.Context, runID string, status int) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.recordCall("journal-writer-failed " + runID)
	if j.failMark != nil {
		return j.failMark
	}
	rec, err := j.open(runID)
	if err != nil {
		return err
	}
	rec.WriterFailureStatus = &status
	return nil
}

func (j *fakeJournal) MarkExportMaterialized(_ context.Context, runID, exportDir string) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.recordCall("journal-export-materialized " + runID)
	if j.failMark != nil {
		return j.failMark
	}
	rec, err := j.open(runID)
	if err != nil {
		return err
	}
	rec.ExportDir = exportDir
	return nil
}

func (j *fakeJournal) Close(_ context.Context, runID string, outcome HandoffJournalOutcome) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.recordCall("journal-close " + runID + " " + string(outcome))
	if j.failClose != nil {
		return j.failClose
	}
	rec, err := j.open(runID)
	if err != nil {
		return err
	}
	o := outcome
	rec.Outcome = &o
	return nil
}

func TestFakeJournalContract(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	j := newFakeJournal()
	rec := testJournalRecord()
	rec.Outcome = nil
	rec.WriterComplete = false

	if err := j.Begin(ctx, rec); err != nil {
		t.Fatalf("Begin = %v, want nil", err)
	}
	if err := j.Begin(ctx, rec); err == nil {
		t.Fatal("second Begin for the same run succeeded; one record per run, ever")
	}
	if err := j.MarkWriterComplete(ctx, rec.RunID); err != nil {
		t.Fatalf("MarkWriterComplete = %v, want nil", err)
	}
	if err := j.MarkSeedObserved(ctx, "other-run", strings.Repeat("12", 20)); err == nil {
		t.Fatal("amendment for an unopened run succeeded")
	}
	if err := j.Close(ctx, rec.RunID, HandoffLoss); err != nil {
		t.Fatalf("Close = %v, want nil", err)
	}
	if err := j.Close(ctx, rec.RunID, HandoffLoss); err == nil {
		t.Fatal("second Close succeeded; Close is terminal")
	}
	if err := j.MarkCredentialObserved(ctx, rec.RunID, strings.Repeat("cd", 32)); err == nil {
		t.Fatal("amendment after Close succeeded")
	}
	snap := j.snapshot(rec.RunID)
	if snap == nil || !snap.WriterComplete || snap.Outcome == nil || *snap.Outcome != HandoffLoss {
		t.Errorf("snapshot = %+v, want writer-complete, closed as loss", snap)
	}
	if j.snapshot("other-run") != nil {
		t.Error("snapshot of an unopened run is non-nil")
	}

	inject := errors.New("fixture: journal write failed")
	j2 := newFakeJournal()
	j2.failBegin = inject
	if err := j2.Begin(ctx, rec); !errors.Is(err, inject) {
		t.Errorf("injected Begin failure = %v, want the injected error", err)
	}
	j3 := newFakeJournal()
	if err := j3.Begin(ctx, rec); err != nil {
		t.Fatalf("Begin = %v, want nil", err)
	}
	j3.failMark = inject
	j3.failClose = inject
	if err := j3.MarkWriterComplete(ctx, rec.RunID); !errors.Is(err, inject) {
		t.Errorf("injected mark failure = %v, want the injected error", err)
	}
	if err := j3.Close(ctx, rec.RunID, HandoffCompleted); !errors.Is(err, inject) {
		t.Errorf("injected close failure = %v, want the injected error", err)
	}
	if got := len(j.calls); got == 0 {
		t.Error("call log recorded nothing")
	}
}

func testJournalRecord() HandoffJournalRecord {
	completed := HandoffCompleted
	return HandoffJournalRecord{
		RunID:               "golden-run",
		OwnershipToken:      "00112233445566778899aabbccddeeff",
		SpecDigest:          strings.Repeat("ab", 32),
		ObservedBaseSHA:     strings.Repeat("12", 20),
		CredentialPreDigest: strings.Repeat("cd", 32),
		WriterComplete:      true,
		Lease: &HandoffJournalLease{
			AuthIdentityID: "identity-fixture",
			Holder:         "holder-fixture",
			Fence:          1,
			AcquiredAt:     time.Date(2026, 7, 1, 11, 0, 0, 0, time.UTC),
			ExpiresAt:      time.Date(2026, 7, 2, 12, 0, 0, 0, time.UTC),
		},
		ExportDir: "/tmp/freeside-handoff-golden-run-out-fixture",
		Outcome:   &completed,
		OpenedAt:  time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC),
	}
}

func TestAuthenticateReleasedExportUsesClosedJournalAsExactAuthority(t *testing.T) {
	t.Parallel()
	journal := newFakeJournal()
	cfg := testConfig()
	cfg.Journal = journal
	backend, err := New(stubRuntime{}, cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	record := testJournalRecord()
	journal.put(record)

	if err := backend.AuthenticateReleasedExport(
		context.Background(), record.RunID, record.ExportDir,
	); err != nil {
		t.Fatalf("AuthenticateReleasedExport(exact): %v", err)
	}
	if err := backend.AuthenticateReleasedExport(
		context.Background(), record.RunID, record.ExportDir+"-counterfeit",
	); !errors.Is(err, ErrInvalidJournalRecord) {
		t.Fatalf("AuthenticateReleasedExport(counterfeit) = %v, want ErrInvalidJournalRecord", err)
	}
	open := record
	open.Outcome = nil
	journal.put(open)
	if err := backend.AuthenticateReleasedExport(
		context.Background(), record.RunID, record.ExportDir,
	); !errors.Is(err, ErrInvalidJournalRecord) {
		t.Fatalf("AuthenticateReleasedExport(open) = %v, want ErrInvalidJournalRecord", err)
	}
}

func TestHandoffStartedDistinguishesAbsenceFromAuthority(t *testing.T) {
	t.Parallel()
	journal := newFakeJournal()
	cfg := testConfig()
	cfg.Journal = journal
	backend, err := New(stubRuntime{}, cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if started, err := backend.HandoffStarted(ctx, "missing-run"); err != nil {
		t.Fatalf("HandoffStarted(missing): %v", err)
	} else if started {
		t.Fatal("missing journal record reported a started handoff")
	}

	record := testJournalRecord()
	journal.put(record)
	if started, err := backend.HandoffStarted(ctx, record.RunID); err != nil {
		t.Fatalf("HandoffStarted(recorded): %v", err)
	} else if !started {
		t.Fatal("authentic journal record did not report a started handoff")
	}
}

func TestHandoffJournalRecordGolden(t *testing.T) {
	t.Parallel()
	got, err := json.MarshalIndent(testJournalRecord(), "", "  ")
	if err != nil {
		t.Fatalf("marshal journal record: %v", err)
	}
	golden.Assert(t, "journal-record", append(got, '\n'))
}

func TestHandoffJournalRecordValidate(t *testing.T) {
	t.Parallel()
	if err := testJournalRecord().Validate(); err != nil {
		t.Fatalf("valid fixture: validate() = %v, want nil", err)
	}

	cases := []struct {
		name   string
		mutate func(*HandoffJournalRecord)
	}{
		{"empty run id", func(r *HandoffJournalRecord) { r.RunID = "" }},
		{"uppercase run id", func(r *HandoffJournalRecord) { r.RunID = "Golden-Run" }},
		{"empty ownership token", func(r *HandoffJournalRecord) { r.OwnershipToken = "" }},
		{"short ownership token", func(r *HandoffJournalRecord) { r.OwnershipToken = "abc123" }},
		{"uppercase ownership token", func(r *HandoffJournalRecord) {
			r.OwnershipToken = strings.ToUpper(r.OwnershipToken)
		}},
		{"empty spec digest", func(r *HandoffJournalRecord) { r.SpecDigest = "" }},
		{"short spec digest", func(r *HandoffJournalRecord) { r.SpecDigest = strings.Repeat("ab", 20) }},
		{"malformed observed base", func(r *HandoffJournalRecord) { r.ObservedBaseSHA = "HEAD" }},
		{"malformed credential pre-digest", func(r *HandoffJournalRecord) { r.CredentialPreDigest = "xyz" }},
		{"unknown instruction composition", func(r *HandoffJournalRecord) {
			r.Instructions = testJournalInstructions()
			r.Instructions.CompositionVersion = "future"
		}},
		{"malformed host instruction digest", func(r *HandoffJournalRecord) {
			r.Instructions = testJournalInstructions()
			r.Instructions.HostDigest = "sha256:abc"
		}},
		{"malformed instruction bundle digest", func(r *HandoffJournalRecord) {
			r.Instructions = testJournalInstructions()
			r.Instructions.BundleDigest = "abc"
		}},
		{"lease without identity", func(r *HandoffJournalRecord) { r.Lease.AuthIdentityID = "" }},
		{"lease without holder", func(r *HandoffJournalRecord) { r.Lease.Holder = "" }},
		{"lease with zero fence", func(r *HandoffJournalRecord) { r.Lease.Fence = 0 }},
		{"lease without a window", func(r *HandoffJournalRecord) { r.Lease.AcquiredAt = time.Time{} }},
		{"lease window without expiry", func(r *HandoffJournalRecord) { r.Lease.ExpiresAt = time.Time{} }},
		{"lease window expiring at acquisition", func(r *HandoffJournalRecord) { r.Lease.ExpiresAt = r.Lease.AcquiredAt }},
		{"relative export dir", func(r *HandoffJournalRecord) { r.ExportDir = "exports/run" }},
		{"unknown outcome", func(r *HandoffJournalRecord) {
			bad := HandoffJournalOutcome("abandoned")
			r.Outcome = &bad
		}},
		{"empty outcome pointer", func(r *HandoffJournalRecord) {
			empty := HandoffJournalOutcome("")
			r.Outcome = &empty
		}},
		{"zero opened_at", func(r *HandoffJournalRecord) { r.OpenedAt = time.Time{} }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := testJournalRecord()
			lease := *r.Lease
			r.Lease = &lease
			tc.mutate(&r)
			if err := r.Validate(); !errors.Is(err, ErrInvalidJournalRecord) {
				t.Errorf("validate() = %v, want ErrInvalidJournalRecord", err)
			}
		})
	}

	open := testJournalRecord()
	open.ObservedBaseSHA = ""
	open.CredentialPreDigest = ""
	open.WriterComplete = false
	open.Lease = nil
	open.ExportDir = ""
	open.Outcome = nil
	if err := open.Validate(); err != nil {
		t.Errorf("open record: validate() = %v, want nil", err)
	}
}

func testJournalInstructions() *HandoffJournalInstructions {
	return &HandoffJournalInstructions{
		CompositionVersion:       instructionCompositionVersion,
		HostDigest:               instructionSourceAbsent,
		RepositoryManifestDigest: strings.Repeat("12", 32),
		BundleDigest:             strings.Repeat("34", 32),
	}
}

func TestHandoffJournalInstructionsAcceptOnlyTheCurrentCompositionVersion(t *testing.T) {
	t.Parallel()
	instructions := testJournalInstructions()
	instructions.CompositionVersion = instructionCompositionVersion
	if err := instructions.Validate(); err != nil {
		t.Errorf("validate(%q) = %v, want nil", instructionCompositionVersion, err)
	}
	record := testJournalRecord()
	record.Instructions = instructions
	if err := record.Validate(); err != nil {
		t.Errorf("record with current instructions: Validate() = %v, want nil", err)
	}

	for _, version := range []string{"claude_explicit_bundle_v2", "claude_explicit_bundle_v4"} {
		refused := testJournalInstructions()
		refused.CompositionVersion = version
		if err := refused.Validate(); err == nil {
			t.Errorf("composition version %q remained valid", version)
		}
	}
}

func TestSpecDigest(t *testing.T) {
	t.Parallel()
	a, err := specDigest(testHandoffSpec())
	if err != nil {
		t.Fatalf("specDigest: %v", err)
	}
	b, err := specDigest(testHandoffSpec())
	if err != nil {
		t.Fatalf("specDigest: %v", err)
	}
	if a != b {
		t.Errorf("equal specs digest differently: %q vs %q", a, b)
	}
	if !sha256HexPattern.MatchString(a) {
		t.Errorf("digest %q is not sha256 hex", a)
	}
	const providerOnlyFixtureDigest = "54fd54d9446397037569dbf8cc9a050e1399b574c66ae5b2450393a78d8f1ebc"
	if a != providerOnlyFixtureDigest {
		t.Errorf("provider_only digest = %q, want the pre-registry fixture %q", a, providerOnlyFixtureDigest)
	}
	emptySet := testHandoffSpec()
	emptySet.RegistryHosts = []string{}
	if got, err := specDigest(emptySet); err != nil || got != a {
		t.Errorf("empty registry set digest = %q, %v; want the absent-field digest %q", got, err, a)
	}

	mutations := map[string]func(*HandoffSpec){
		"run id":         func(s *HandoffSpec) { s.RunID = "other-run" },
		"registry hosts": func(s *HandoffSpec) { s.RegistryHosts = []string{"registry.npmjs.org"} },
		"agent command":  func(s *HandoffSpec) { s.Agent.Command = []string{"sh", "-c", "false"} },
		"mount writable": func(s *HandoffSpec) { s.Agent.CredentialMounts[0].Writable = true },
		"vendor instructions": func(s *HandoffSpec) {
			s.Agent.VendorInstructions.Body = []byte("changed after admission")
		},
		"instruction boundary": func(s *HandoffSpec) {
			s.Agent.InstructionPolicy.Boundaries = []InvocationBoundary{InvocationStartup}
		},
		"lease claim": func(s *HandoffSpec) {
			s.AuthStoreLease = &AuthStoreLeaseClaim{AuthIdentityID: "id", Holder: "h"}
		},
	}
	for name, mutate := range mutations {
		s := testHandoffSpec()
		mutate(&s)
		got, err := specDigest(s)
		if err != nil {
			t.Fatalf("specDigest(%s): %v", name, err)
		}
		if got == a {
			t.Errorf("spec differing in %s digests identically", name)
		}
	}
}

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
