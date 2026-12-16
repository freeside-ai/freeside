package publish_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

type fakeResolver struct {
	cand        publish.Candidate
	producing   domain.InvocationID
	approved    map[domain.Digest]bool
	publishHead func(context.Context, publish.GatedHead) error
	err         error
}

func (r fakeResolver) Resolve(context.Context, publish.Intent) (publish.RecoveryCandidate, error) {
	return publish.RecoveryCandidate{
		Candidate:             r.cand,
		ProducingInvocationID: r.producing,
		ApprovedRecipes:       r.approved,
		PublishHead:           r.publishHead,
	}, r.err
}

var _ publish.CandidateResolver = fakeResolver{}

type drainHarness struct {
	store  *store.Store
	gh     *fakeGitHub
	ledger *publish.StoreLedger
	pub    *publish.Publisher
}

type mutableWorkflowAuditor struct {
	audit *domain.WorkflowAudit
}

func (a mutableWorkflowAuditor) Audit(context.Context, string, string) (domain.WorkflowAudit, error) {
	return *a.audit, nil
}

func (mutableWorkflowAuditor) AuditDefaultBranch(context.Context, string, string, string) (*domain.WorkflowAudit, error) {
	return nil, nil
}

func (a mutableWorkflowAuditor) AuditCandidateBase(_ context.Context, _, ref, sha, _ string) (domain.WorkflowAudit, error) {
	audit := *a.audit
	audit.AuditedRef, audit.AuditedCommitSHA = ref, sha
	return audit, nil
}

func newDrainHarness(t *testing.T) drainHarness {
	return newDrainHarnessWithTrust(t, conformantTrust(t))
}

func newDrainHarnessWithTrust(t *testing.T, trust publish.TrustSource) drainHarness {
	t.Helper()
	s := newTestStore(t)
	ledger, err := publish.NewStoreLedger(s)
	if err != nil {
		t.Fatalf("NewStoreLedger: %v", err)
	}
	gh := newFakeGitHub(t)
	return drainHarness{store: s, gh: gh, ledger: ledger, pub: newTestPublisherWithTrust(t, gh, ledger, trust)}
}

func resolverFor(t *testing.T, c publish.Candidate) fakeResolver {
	t.Helper()
	return fakeResolver{
		cand: c, approved: testApprovedRecipes(),
		publishHead: func(context.Context, publish.GatedHead) error { return nil },
	}
}

func testCandidateIdentity(t *testing.T) publish.Identity {
	t.Helper()
	recipe := testRecipe
	id, err := publish.DeriveIdentity(publish.IdentityInput{
		Repo:            "freeside-ai/evidence-repo",
		BaseRef:         "main",
		SourceHeadSHA:   testHeadSHA,
		ArtifactDigests: []domain.Digest{testArtifactD},
		RecipeDigest:    &recipe,
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func countRequests(log []string, want string) int {
	n := 0
	for _, r := range log {
		if r == want {
			n++
		}
	}
	return n
}

func pendingPublications(t *testing.T, s *store.Store) []store.QueueEntry {
	t.Helper()
	var pending []store.QueueEntry
	if err := s.Read(context.Background(), func(tx *store.ReadTx) error {
		entries, err := tx.ListPendingOutbox(context.Background(), publish.IntentKindPublication)
		pending = entries
		return err
	}); err != nil {
		t.Fatalf("list pending: %v", err)
	}
	return pending
}

func assertOutcomeRecorded(t *testing.T, s *store.Store, key string, want publish.Outcome) {
	t.Helper()
	payload, err := want.Encode()
	if err != nil {
		t.Fatalf("encode expected outcome: %v", err)
	}
	if err := s.WriteInternal(context.Background(), func(tx *store.InternalTx) error {
		entry, inserted, err := tx.RecordInbox(context.Background(), key, publish.IntentKindOutcome, payload)
		if err != nil {
			return err
		}
		if inserted {
			return fmt.Errorf("no outcome was recorded under %s", key)
		}
		if !bytes.Equal(entry.Payload, payload) {
			return fmt.Errorf("recorded outcome = %s, want %s", entry.Payload, payload)
		}
		return nil
	}); err != nil {
		t.Errorf("outcome assertion: %v", err)
	}
}

func TestDrainConvergesPendingIntent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newDrainHarness(t)
	cand := testCandidate(t)

	if _, err := h.pub.Publish(ctx, cand, testApprovedRecipes()); err != nil {
		t.Fatalf("seed publish: %v", err)
	}
	if got := len(pendingPublications(t, h.store)); got != 1 {
		t.Fatalf("pending after seed publish = %d, want 1", got)
	}

	n, err := publish.DrainPendingPublications(ctx, h.store, h.pub, resolverFor(t, cand))
	if err != nil {
		t.Fatalf("drain: %v", err)
	}
	if n != 1 {
		t.Errorf("drain finalized %d, want 1", n)
	}

	if got := len(h.gh.refs); got != 1 {
		t.Errorf("branches = %d, want 1", got)
	}
	createPR := http.MethodPost + " " + testRepoPath + "/pulls"
	if got := countRequests(h.gh.requestLog(), createPR); got != 1 {
		t.Errorf("PR creations = %d, want exactly 1 (the drain converged, not re-created)", got)
	}
	if got := len(pendingPublications(t, h.store)); got != 0 {
		t.Errorf("pending after drain = %d, want 0 (dispatched)", got)
	}

	id := testCandidateIdentity(t)
	assertOutcomeRecorded(t, h.store, publish.OutcomeKey(id), publish.Outcome{
		Identity:         id.Digest(),
		Repo:             "freeside-ai/evidence-repo",
		BaseRef:          "main",
		HeadSHA:          testHeadSHA,
		Branch:           id.BranchName(),
		PRNumber:         101,
		EvidenceEligible: true,
	})
}

func TestDrainExecutionIntentReauthenticatesRecordedExport(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	storePath := filepath.Join(t.TempDir(), "store.db")
	s := storetest.Open(t, storePath, executionStoreOptions())
	seedDecisionRecords(t, s)
	head := testHeadSHA
	reservation := seedExecutionPublicationChain(
		t, s, executionChainOptions{exportHead: &head},
	)
	gh := newFakeGitHub(t)
	pub := storeBackedPublisher(
		t, s, gh, fixedWorkflowAuditor{audit: executionWorkflowAudit(t)},
	)
	candidate := testCandidate(t)
	candidate.RunID = reservation.RunID
	withTestHandoff(t, s, &candidate)
	execution := publish.ExecutionCandidate{
		Candidate:             candidate,
		ProducingInvocationID: testProducingInvocationID,
	}
	errAfterIntent := errors.New("stop after execution intent")
	if _, err := pub.PublishExecutionAfterGateAndFinalize(
		ctx, execution, testApprovedRecipes(),
		func(context.Context, publish.GatedHead) error {
			return errAfterIntent
		},
	); !errors.Is(err, errAfterIntent) {
		t.Fatalf("seed pending execution intent = %v, want callback failure", err)
	}
	pending := pendingPublications(t, s)
	if len(pending) != 1 {
		t.Fatalf("pending execution intents = %d, want 1", len(pending))
	}
	intent, err := publish.DecodeIntent(pending[0].Payload)
	if err != nil {
		t.Fatalf("decode pending execution intent: %v", err)
	}
	if intent.ProducingInvocationID != testProducingInvocationID {
		t.Fatalf("pending intent producing invocation = %q, want %q",
			intent.ProducingInvocationID, testProducingInvocationID)
	}
	if intent.ReservationRunID != candidate.RunID {
		t.Fatalf("pending intent reservation run = %q, want %q",
			intent.ReservationRunID, candidate.RunID)
	}

	withoutSource := resolverFor(t, candidate)
	if _, err := publish.DrainPendingPublications(
		ctx, s, pub, withoutSource,
	); err == nil {
		t.Fatal("drain accepted a resolver that dropped the producing invocation")
	}
	if requests := gh.requestLog(); len(requests) != 0 {
		t.Fatalf("dropped producing invocation reached forge: %v", requests)
	}
	if got := len(pendingPublications(t, s)); got != 1 {
		t.Fatalf("pending after source-binding refusal = %d, want 1", got)
	}

	wrongRun := resolverFor(t, candidate)
	wrongRun.producing = testProducingInvocationID
	wrongRun.cand.RunID = "run-other"
	if _, err := publish.DrainPendingPublications(
		ctx, s, pub, wrongRun,
	); err == nil {
		t.Fatal("drain accepted a resolver that changed the reserving run")
	}
	if requests := gh.requestLog(); len(requests) != 0 {
		t.Fatalf("changed reserving run reached forge: %v", requests)
	}
	if got := len(pendingPublications(t, s)); got != 1 {
		t.Fatalf("pending after run-binding refusal = %d, want 1", got)
	}

	raw, err := sql.Open("sqlite", storePath)
	if err != nil {
		t.Fatalf("open raw test database: %v", err)
	}
	if _, err := raw.ExecContext(
		ctx,
		`DELETE FROM execution_exports WHERE invocation_id = ?`,
		testProducingInvocationID,
	); err != nil {
		_ = raw.Close()
		t.Fatalf("remove execution export: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close raw test database: %v", err)
	}

	transportCalls := 0
	resolver := resolverFor(t, candidate)
	resolver.producing = testProducingInvocationID
	resolver.publishHead = func(context.Context, publish.GatedHead) error {
		transportCalls++
		return nil
	}
	if _, err := publish.DrainPendingPublications(
		ctx, s, pub, resolver,
	); !errors.Is(err, publish.ErrExecutionExportMissing) {
		t.Fatalf("drain without execution export = %v, want missing export", err)
	}
	if transportCalls != 0 {
		t.Fatalf("missing export reached recovered transport %d time(s)", transportCalls)
	}
	if requests := gh.requestLog(); len(requests) != 0 {
		t.Fatalf("missing export reached forge during recovery: %v", requests)
	}
	if got := len(pendingPublications(t, s)); got != 1 {
		t.Fatalf("pending after refused recovery = %d, want 1", got)
	}
}

func TestDrainRecoversHeadTransportBeforeForgeConvergence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newDrainHarness(t)
	cand := testCandidate(t)
	id := testCandidateIdentity(t)
	key, err := publish.IntentKey(cand.InvocationID, publish.IntentKindPublication)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := publish.Intent{
		FormatVersion: publish.IntentFormatCurrent,
		Identity:      id.Digest(), InvocationID: cand.InvocationID,
		Branch: id.BranchName(),
		Repo:   cand.Repo, BaseRef: cand.BaseRef, SourceHeadSHA: cand.HeadSHA,
		AuthorizationID: *cand.AuthorizationID,
	}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.ledger.Record(
		ctx, key, publish.IntentKindPublication, payload,
		nil,
	); err != nil {
		t.Fatalf("record intent: %v", err)
	}

	transportCalls := 0
	resolver := resolverFor(t, cand)
	resolver.publishHead = func(_ context.Context, gated publish.GatedHead) error {
		transportCalls++
		h.gh.mu.Lock()
		h.gh.refs[gated.Identity().BranchName()] = cand.HeadSHA
		h.gh.mu.Unlock()
		return nil
	}
	if n, err := publish.DrainPendingPublications(
		ctx, h.store, h.pub, resolver,
	); err != nil || n != 1 {
		t.Fatalf("drain = %d, %v, want 1, nil", n, err)
	}
	if transportCalls != 1 {
		t.Fatalf("recovered transport calls = %d, want 1", transportCalls)
	}
	if refs, prs := len(h.gh.refs), len(h.gh.prs); refs != 1 || prs != 1 {
		t.Fatalf("recovered forge resources = refs:%d prs:%d, want 1 each", refs, prs)
	}
}

func TestPublishAfterGateAndFinalizeDoesNotRegateReturnedResult(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	audit := testWorkflowAudit(t)
	s := newTestStore(t)
	seedDecisionRecords(t, s)
	gh := newFakeGitHub(t)
	pub := storeBackedPublisher(t, s, gh, mutableWorkflowAuditor{audit: &audit})
	cand := testCandidate(t)

	result, err := pub.PublishAfterGateAndFinalize(
		ctx,
		cand,
		testApprovedRecipes(),
		func(_ context.Context, gated publish.GatedHead) error {
			gh.mu.Lock()
			gh.refs[gated.Identity().BranchName()] = cand.HeadSHA
			gh.mu.Unlock()
			audit.OIDCAvailable = true
			return nil
		},
	)
	if err != nil {
		t.Fatalf("publish and finalize returned result: %v", err)
	}
	if result.PRNumber != 101 {
		t.Fatalf("result = %+v, want PR 101", result)
	}
	if got := len(pendingPublications(t, s)); got != 0 {
		t.Fatalf("pending after direct finalize = %d, want 0", got)
	}
	id := testCandidateIdentity(t)
	assertOutcomeRecorded(t, s, publish.OutcomeKey(id), publish.Outcome{
		Identity:         id.Digest(),
		Repo:             cand.Repo,
		BaseRef:          cand.BaseRef,
		HeadSHA:          cand.HeadSHA,
		Branch:           id.BranchName(),
		PRNumber:         101,
		EvidenceEligible: true,
	})
}

func TestDrainNoPending(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newDrainHarness(t)

	n, err := publish.DrainPendingPublications(ctx, h.store, h.pub, resolverFor(t, testCandidate(t)))
	if err != nil {
		t.Fatalf("drain: %v", err)
	}
	if n != 0 {
		t.Errorf("drain finalized %d, want 0", n)
	}
	if got := len(h.gh.requestLog()); got != 0 {
		t.Errorf("GitHub requests = %d, want 0", got)
	}
}

func TestDrainPublicationIntentScopesRecoveryToInvocation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newDrainHarness(t)
	first := testCandidate(t)
	second := first
	second.InvocationID = "inv-0002"

	if _, err := h.pub.Publish(ctx, first, testApprovedRecipes()); err != nil {
		t.Fatalf("publish first: %v", err)
	}
	if _, err := h.pub.Publish(ctx, second, testApprovedRecipes()); err != nil {
		t.Fatalf("publish second: %v", err)
	}
	if got := len(pendingPublications(t, h.store)); got != 2 {
		t.Fatalf("pending before scoped drain = %d, want 2", got)
	}

	n, err := publish.DrainPublicationIntent(
		ctx, h.store, h.pub, resolverFor(t, second), second.InvocationID,
	)
	if err != nil {
		t.Fatalf("scoped drain: %v", err)
	}
	if n != 1 {
		t.Fatalf("scoped drain finalized %d, want 1", n)
	}
	pending := pendingPublications(t, h.store)
	firstKey, err := publish.IntentKey(first.InvocationID, publish.IntentKindPublication)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].IdempotencyKey != firstKey {
		t.Fatalf("pending after scoped drain = %+v, want only %q", pending, firstKey)
	}
}

func TestDrainRejectsCorruptIntent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newDrainHarness(t)

	corruptKey := "publish/inv-corrupt/" + publish.IntentKindPublication
	payload, err := publish.Intent{
		FormatVersion:   publish.IntentFormatCurrent,
		Identity:        testCandidateIdentity(t).Digest(),
		Branch:          testCandidateIdentity(t).BranchName(),
		InvocationID:    "inv-other",
		Repo:            "freeside-ai/evidence-repo",
		BaseRef:         "main",
		SourceHeadSHA:   testHeadSHA,
		AuthorizationID: testCandidateAuthorization(t).ID,
	}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, _, err := tx.EnqueueOutbox(ctx, corruptKey, publish.IntentKindPublication, payload)
		return err
	}); err != nil {
		t.Fatalf("seed corrupt intent: %v", err)
	}

	if _, err := publish.DrainPendingPublications(ctx, h.store, h.pub, resolverFor(t, testCandidate(t))); err == nil {
		t.Fatal("corrupt intent drained, want error")
	}
	if got := len(h.gh.requestLog()); got != 0 {
		t.Errorf("GitHub requests = %d, want 0 (corrupt intent never reached GitHub)", got)
	}
	pending := pendingPublications(t, h.store)
	if len(pending) != 1 || pending[0].IdempotencyKey != corruptKey {
		t.Errorf("pending = %v, want the corrupt row still pending", pending)
	}
}

func TestDrainRejectsDivergedResolver(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newDrainHarness(t)

	id := testCandidateIdentity(t)
	key, err := publish.IntentKey("inv-0001", publish.IntentKindPublication)
	if err != nil {
		t.Fatal(err)
	}
	intentPayload, err := publish.Intent{
		FormatVersion:   publish.IntentFormatCurrent,
		Identity:        id.Digest(),
		Branch:          id.BranchName(),
		InvocationID:    "inv-0001",
		Repo:            "freeside-ai/evidence-repo",
		BaseRef:         "main",
		SourceHeadSHA:   testHeadSHA,
		AuthorizationID: testCandidateAuthorization(t).ID,
	}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.ledger.Record(ctx, key, publish.IntentKindPublication, intentPayload, nil); err != nil {
		t.Fatalf("seed intent: %v", err)
	}

	recipe := testRecipe
	diverged := publish.Candidate{
		Repo:         "freeside-ai/evidence-repo",
		BaseRef:      "main",
		HeadSHA:      testOtherSHA,
		Title:        "Diverged candidate",
		Body:         "Different content.",
		Artifacts:    []domain.Artifact{testArtifact(t, testOtherSHA)},
		RecipeDigest: &recipe,
		InvocationID: "inv-0001",
	}

	if _, err := publish.DrainPendingPublications(ctx, h.store, h.pub, fakeResolver{cand: diverged, approved: testApprovedRecipes()}); err == nil {
		t.Fatal("diverged resolver drained, want error")
	}
	if got := len(h.gh.requestLog()); got != 0 {
		t.Errorf("GitHub requests = %d, want 0 (refused before any effect)", got)
	}
	if got := len(h.gh.refs); got != 0 {
		t.Errorf("branches = %d, want 0", got)
	}
	if got := len(pendingPublications(t, h.store)); got != 1 {
		t.Errorf("pending = %d, want 1 (intent stays pending)", got)
	}
}

func TestDrainRejectsInvocationMismatch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newDrainHarness(t)

	id := testCandidateIdentity(t)
	key, err := publish.IntentKey("inv-0001", publish.IntentKindPublication)
	if err != nil {
		t.Fatal(err)
	}
	intentPayload, err := publish.Intent{
		FormatVersion:   publish.IntentFormatCurrent,
		Identity:        id.Digest(),
		Branch:          id.BranchName(),
		InvocationID:    "inv-0001",
		Repo:            "freeside-ai/evidence-repo",
		BaseRef:         "main",
		SourceHeadSHA:   testHeadSHA,
		AuthorizationID: testCandidateAuthorization(t).ID,
	}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.ledger.Record(ctx, key, publish.IntentKindPublication, intentPayload, nil); err != nil {
		t.Fatalf("seed intent: %v", err)
	}

	mismatched := testCandidate(t)
	mismatched.InvocationID = "inv-other"

	if _, err := publish.DrainPendingPublications(ctx, h.store, h.pub, fakeResolver{cand: mismatched, approved: testApprovedRecipes()}); err == nil {
		t.Fatal("invocation mismatch drained, want error")
	}
	if got := len(h.gh.requestLog()); got != 0 {
		t.Errorf("GitHub requests = %d, want 0 (refused before any effect)", got)
	}
	pending := pendingPublications(t, h.store)
	if len(pending) != 1 || pending[0].IdempotencyKey != key {
		t.Errorf("pending = %v, want only the original intent (no second row under the resolver's invocation)", pending)
	}
}

func TestDrainRejectsAuthorizationMismatch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newDrainHarness(t)

	id := testCandidateIdentity(t)
	key, err := publish.IntentKey("inv-0001", publish.IntentKindPublication)
	if err != nil {
		t.Fatal(err)
	}
	intentPayload, err := publish.Intent{
		FormatVersion:   publish.IntentFormatCurrent,
		Identity:        id.Digest(),
		Branch:          id.BranchName(),
		InvocationID:    "inv-0001",
		Repo:            "freeside-ai/evidence-repo",
		BaseRef:         "main",
		SourceHeadSHA:   testHeadSHA,
		AuthorizationID: testCandidateAuthorization(t).ID,
	}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.ledger.Record(ctx, key, publish.IntentKindPublication, intentPayload, nil); err != nil {
		t.Fatalf("seed intent: %v", err)
	}

	otherIn := authorizingInput(t)
	otherIn.InvocationID = "inv-verify-other"
	otherID := newAuthorization(t, otherIn).ID
	retargeted := testCandidate(t)
	retargeted.AuthorizationID = &otherID

	if _, err := publish.DrainPendingPublications(ctx, h.store, h.pub, fakeResolver{cand: retargeted, approved: testApprovedRecipes()}); err == nil {
		t.Fatal("authorization mismatch drained, want error")
	}
	if got := len(h.gh.requestLog()); got != 0 {
		t.Errorf("GitHub requests = %d, want 0 (refused before any effect)", got)
	}
	pending := pendingPublications(t, h.store)
	if len(pending) != 1 || pending[0].IdempotencyKey != key {
		t.Errorf("pending = %v, want the original intent still pending", pending)
	}
}

func TestDrainRefusesForeignOutcomeRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newDrainHarness(t)
	cand := testCandidate(t)

	if _, err := h.pub.Publish(ctx, cand, testApprovedRecipes()); err != nil {
		t.Fatalf("seed publish: %v", err)
	}
	id := testCandidateIdentity(t)
	if err := h.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, _, err := tx.RecordInbox(ctx, publish.OutcomeKey(id), publish.IntentKindOutcome, []byte(`{"foreign":true}`))
		return err
	}); err != nil {
		t.Fatalf("seed foreign outcome: %v", err)
	}

	if _, err := publish.DrainPendingPublications(ctx, h.store, h.pub, resolverFor(t, cand)); err == nil {
		t.Fatal("drain finalized over a foreign outcome row, want error")
	}
	if got := len(pendingPublications(t, h.store)); got != 1 {
		t.Errorf("pending = %d, want 1 (finalize rolled back, intent not dispatched)", got)
	}
}

func TestDrainRefusesForeignOutcomeKind(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newDrainHarness(t)
	cand := testCandidate(t)

	res, err := h.pub.Publish(ctx, cand, testApprovedRecipes())
	if err != nil {
		t.Fatalf("seed publish: %v", err)
	}
	outcome := publish.Outcome{
		Identity:         res.Identity.Digest(),
		Repo:             cand.Repo,
		BaseRef:          cand.BaseRef,
		HeadSHA:          cand.HeadSHA,
		Branch:           res.Branch,
		PRNumber:         res.PRNumber,
		EvidenceEligible: true,
	}
	payload, err := outcome.Encode()
	if err != nil {
		t.Fatalf("encode outcome: %v", err)
	}
	if err := h.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, _, err := tx.RecordInbox(ctx, publish.OutcomeKey(res.Identity), "foreign.kind", payload)
		return err
	}); err != nil {
		t.Fatalf("seed foreign outcome kind: %v", err)
	}

	if _, err := publish.DrainPendingPublications(ctx, h.store, h.pub, resolverFor(t, cand)); err == nil {
		t.Fatal("drain finalized over a foreign-kind outcome row, want error")
	}
	if got := len(pendingPublications(t, h.store)); got != 1 {
		t.Errorf("pending = %d, want 1 (finalize rolled back, intent not dispatched)", got)
	}
}

func TestPublishIdentityMatchesDerivation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newDrainHarness(t)
	res, err := h.pub.Publish(ctx, testCandidate(t), testApprovedRecipes())
	if err != nil {
		t.Fatalf("publish: %v", err)
	}
	if res.Identity.Digest() != testCandidateIdentity(t).Digest() {
		t.Errorf("Result.Identity = %s, want the derived identity %s", res.Identity.Digest(), testCandidateIdentity(t).Digest())
	}
}

func TestDrainRefusesAnExecutionIntentWithoutHeadTransport(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := storetest.Open(t, filepath.Join(t.TempDir(), "store.db"), executionStoreOptions())
	seedDecisionRecords(t, s)
	head := testHeadSHA
	reservation := seedExecutionPublicationChain(
		t, s, executionChainOptions{exportHead: &head},
	)
	gh := newFakeGitHub(t)
	pub := storeBackedPublisher(
		t, s, gh, fixedWorkflowAuditor{audit: executionWorkflowAudit(t)},
	)
	candidate := testCandidate(t)
	candidate.RunID = reservation.RunID
	withTestHandoff(t, s, &candidate)
	errAfterIntent := errors.New("stop after execution intent")
	if _, err := pub.PublishExecutionAfterGateAndFinalize(
		ctx, publish.ExecutionCandidate{
			Candidate:             candidate,
			ProducingInvocationID: testProducingInvocationID,
		}, testApprovedRecipes(),
		func(context.Context, publish.GatedHead) error {
			return errAfterIntent
		},
	); !errors.Is(err, errAfterIntent) {
		t.Fatalf("seed pending execution intent = %v, want callback failure", err)
	}

	resolver := resolverFor(t, candidate)
	resolver.producing = testProducingInvocationID
	resolver.publishHead = nil
	if _, err := publish.DrainPendingPublications(ctx, s, pub, resolver); err == nil {
		t.Fatal("drain recovered an execution intent with no head transport")
	}
	if requests := gh.requestLog(); len(requests) != 0 {
		t.Fatalf("recovery without a head transport reached the forge: %v", requests)
	}
	if got := len(pendingPublications(t, s)); got != 1 {
		t.Fatalf("pending after refused recovery = %d, want 1", got)
	}
}

func TestDrainTwoInvocationsOfOneContentConvergeOnOneOutcome(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newDrainHarness(t)
	first := testCandidate(t)
	second := first
	second.InvocationID = "inv-0002"
	for _, c := range []publish.Candidate{first, second} {
		if _, err := h.pub.Publish(ctx, c, testApprovedRecipes()); err != nil {
			t.Fatalf("publish %s: %v", c.InvocationID, err)
		}
	}
	for _, c := range []publish.Candidate{first, second} {
		n, err := publish.DrainPublicationIntent(ctx, h.store, h.pub, resolverFor(t, c), c.InvocationID)
		if err != nil || n != 1 {
			t.Fatalf("drain %s: finalized %d, %v; want 1 and no conflict", c.InvocationID, n, err)
		}
	}
	id := testCandidateIdentity(t)
	assertOutcomeRecorded(t, h.store, publish.OutcomeKey(id), publish.Outcome{
		Identity: id.Digest(), Repo: "freeside-ai/evidence-repo", BaseRef: "main",
		HeadSHA: testHeadSHA, Branch: id.BranchName(), PRNumber: 101, EvidenceEligible: true,
	})
}
