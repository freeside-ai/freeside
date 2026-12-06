package publish_test

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
)

func (g *fakeGitHub) quietServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(strayrequest.Ignore(http.HandlerFunc(g.handle)))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.Start()
	t.Cleanup(srv.Close)
	return srv
}

func (g *fakeGitHub) failOnce(method, pathSubstr string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.onRequest = func(m, p string) {
		if m == method && strings.Contains(p, pathSubstr) {
			g.onRequest = nil
			panic("failpoint: " + m + " " + p)
		}
	}
}

func openKillHarness(t *testing.T, dbPath string, client *http.Client, baseURL string, ts publish.TokenSource) (*store.Store, *publish.Publisher) {
	t.Helper()
	s := storetest.Open(t, dbPath, store.Options{})
	ledger, err := publish.NewStoreLedger(s)
	if err != nil {
		t.Fatalf("NewStoreLedger: %v", err)
	}
	trust, err := publish.NewStoreTrustSource(s)
	if err != nil {
		t.Fatalf("NewStoreTrustSource: %v", err)
	}
	authz, err := publish.NewStoreAuthorizationSource(s)
	if err != nil {
		t.Fatalf("NewStoreAuthorizationSource: %v", err)
	}
	return s, publish.NewPublisher(
		ts, client, baseURL, fixedWorkflowAuditor{audit: testWorkflowAudit(t)},
		ledger, trust, authz,
	)
}

func createRefRequest() string { return http.MethodPost + " " + testRepoPath + "/git/refs" }
func createPRRequest() string  { return http.MethodPost + " " + testRepoPath + "/pulls" }

func assertConverged(t *testing.T, s *store.Store, gh *fakeGitHub, cand publish.Candidate) {
	t.Helper()
	if got := len(gh.refs); got != 1 {
		t.Errorf("branches = %d, want 1", got)
	}
	if got := len(gh.prs); got != 1 {
		t.Errorf("pull requests = %d, want 1", got)
	}
	if got := countRequests(gh.requestLog(), createRefRequest()); got != 1 {
		t.Errorf("branch creations = %d, want exactly 1", got)
	}
	if got := countRequests(gh.requestLog(), createPRRequest()); got != 1 {
		t.Errorf("PR creations = %d, want exactly 1", got)
	}
	if got := len(pendingPublications(t, s)); got != 0 {
		t.Errorf("pending intents = %d, want 0", got)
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

func TestKillBeforeExternalEffect(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "store.db")
	gh := newFakeGitHub(t)
	srv := gh.quietServer(t)
	cand := testCandidate(t)

	s1, p1 := openKillHarness(t, dbPath, srv.Client(), srv.URL, testTokenSource())
	seedTrust(t, s1, testTrustRepo)
	seedAuthz(t, s1, testCandidateAuthorization(t))
	gh.failOnce(http.MethodGet, "/git/ref/")
	if _, err := p1.Publish(ctx, cand, testApprovedRecipes()); err == nil {
		t.Fatal("publish reached GitHub without hitting the failpoint")
	}
	if got := len(pendingPublications(t, s1)); got != 1 {
		t.Fatalf("pending after seed = %d, want 1 (intent committed)", got)
	}
	if len(gh.refs) != 0 || len(gh.prs) != 0 {
		t.Fatalf("external effect happened before the failpoint: refs=%d prs=%d", len(gh.refs), len(gh.prs))
	}
	if err := s1.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	s2, p2 := openKillHarness(t, dbPath, srv.Client(), srv.URL, testTokenSource())
	defer func() { _ = s2.Close() }()
	n, err := publish.DrainPendingPublications(ctx, s2, p2, resolverFor(t, cand))
	if err != nil {
		t.Fatalf("drain: %v", err)
	}
	if n != 1 {
		t.Errorf("drain finalized %d, want 1", n)
	}
	assertConverged(t, s2, gh, cand)
}

func TestKillAfterBranchBeforePR(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "store.db")
	gh := newFakeGitHub(t)
	srv := gh.quietServer(t)
	cand := testCandidate(t)

	s1, p1 := openKillHarness(t, dbPath, srv.Client(), srv.URL, testTokenSource())
	seedTrust(t, s1, testTrustRepo)
	seedAuthz(t, s1, testCandidateAuthorization(t))
	gh.failOnce(http.MethodPost, "/pulls")
	if _, err := p1.Publish(ctx, cand, testApprovedRecipes()); err == nil {
		t.Fatal("publish created the PR without hitting the failpoint")
	}
	if len(gh.refs) != 1 {
		t.Fatalf("branches after seed = %d, want 1", len(gh.refs))
	}
	if len(gh.prs) != 0 {
		t.Fatalf("pull requests after seed = %d, want 0 (died before PR)", len(gh.prs))
	}
	if err := s1.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	s2, p2 := openKillHarness(t, dbPath, srv.Client(), srv.URL, testTokenSource())
	defer func() { _ = s2.Close() }()
	n, err := publish.DrainPendingPublications(ctx, s2, p2, resolverFor(t, cand))
	if err != nil {
		t.Fatalf("drain: %v", err)
	}
	if n != 1 {
		t.Errorf("drain finalized %d, want 1", n)
	}
	assertConverged(t, s2, gh, cand)
}

func TestKillAfterPublishBeforeAcceptance(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "store.db")
	gh := newFakeGitHub(t)
	srv := gh.quietServer(t)
	cand := testCandidate(t)

	s1, p1 := openKillHarness(t, dbPath, srv.Client(), srv.URL, testTokenSource())
	seedTrust(t, s1, testTrustRepo)
	seedAuthz(t, s1, testCandidateAuthorization(t))
	if _, err := p1.Publish(ctx, cand, testApprovedRecipes()); err != nil {
		t.Fatalf("seed publish: %v", err)
	}
	writesBefore := len(gh.writeRequests())
	if err := s1.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	s2, p2 := openKillHarness(t, dbPath, srv.Client(), srv.URL, testTokenSource())
	defer func() { _ = s2.Close() }()
	n, err := publish.DrainPendingPublications(ctx, s2, p2, resolverFor(t, cand))
	if err != nil {
		t.Fatalf("drain: %v", err)
	}
	if n != 1 {
		t.Errorf("drain finalized %d, want 1", n)
	}
	if got := len(gh.writeRequests()); got != writesBefore {
		t.Errorf("write requests after recovery = %d, want %d (no second external effect)", got, writesBefore)
	}
	assertConverged(t, s2, gh, cand)
}

func TestKillAfterAcceptance(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "store.db")
	gh := newFakeGitHub(t)
	srv := gh.quietServer(t)
	cand := testCandidate(t)

	s1, p1 := openKillHarness(t, dbPath, srv.Client(), srv.URL, testTokenSource())
	seedTrust(t, s1, testTrustRepo)
	seedAuthz(t, s1, testCandidateAuthorization(t))
	if _, err := p1.Publish(ctx, cand, testApprovedRecipes()); err != nil {
		t.Fatalf("seed publish: %v", err)
	}
	if n, err := publish.DrainPendingPublications(ctx, s1, p1, resolverFor(t, cand)); err != nil || n != 1 {
		t.Fatalf("seed drain = (%d, %v), want (1, nil)", n, err)
	}
	requestsBefore := len(gh.requestLog())
	if err := s1.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	s2, p2 := openKillHarness(t, dbPath, srv.Client(), srv.URL, testTokenSource())
	defer func() { _ = s2.Close() }()
	n, err := publish.DrainPendingPublications(ctx, s2, p2, resolverFor(t, cand))
	if err != nil {
		t.Fatalf("drain: %v", err)
	}
	if n != 0 {
		t.Errorf("drain finalized %d, want 0 (already accepted)", n)
	}
	if got := len(gh.requestLog()); got != requestsBefore {
		t.Errorf("GitHub requests after re-drain = %d, want %d (no double advance)", got, requestsBefore)
	}
	assertConverged(t, s2, gh, cand)
}

func TestDrainReGateDriftLeavesPending(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newDrainHarness(t)
	cand := testCandidate(t)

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
		Repo:            cand.Repo,
		BaseRef:         cand.BaseRef,
		SourceHeadSHA:   cand.HeadSHA,
		AuthorizationID: testCandidateAuthorization(t).ID,
	}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.ledger.Record(ctx, key, publish.IntentKindPublication, intentPayload, nil); err != nil {
		t.Fatalf("seed intent: %v", err)
	}

	drifted := fakeResolver{cand: cand, approved: map[domain.Digest]bool{}}
	if _, err := publish.DrainPendingPublications(ctx, h.store, h.pub, drifted); err == nil {
		t.Fatal("drain converged an ineligible candidate, want error")
	}
	if got := len(h.gh.requestLog()); got != 0 {
		t.Errorf("GitHub requests = %d, want 0 (re-gate failed before any effect)", got)
	}
	if got := len(pendingPublications(t, h.store)); got != 1 {
		t.Errorf("pending = %d, want 1 (no false-eligible outcome, intent stays pending)", got)
	}
}

func TestDrainTrustDriftLeavesPending(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	profile := testTrustProfile(t)
	audit := testWorkflowAudit(t)
	audit.OIDCAvailable = true
	h := newDrainHarnessWithTrust(t, memoryTrustSource{profile: &profile, audit: &audit})
	cand := testCandidate(t)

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
		Repo:            cand.Repo,
		BaseRef:         cand.BaseRef,
		SourceHeadSHA:   cand.HeadSHA,
		AuthorizationID: testCandidateAuthorization(t).ID,
	}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.ledger.Record(ctx, key, publish.IntentKindPublication, intentPayload, nil); err != nil {
		t.Fatalf("seed intent: %v", err)
	}

	if _, err := publish.DrainPendingPublications(ctx, h.store, h.pub, resolverFor(t, cand)); !errors.Is(err, publish.ErrTrustProfileDrift) {
		t.Fatalf("drain error = %v, want ErrTrustProfileDrift", err)
	}
	if got := len(h.gh.requestLog()); got != 0 {
		t.Errorf("GitHub requests = %d, want 0 (drift gate failed before any effect)", got)
	}
	if got := len(pendingPublications(t, h.store)); got != 1 {
		t.Errorf("pending = %d, want 1 (intent stays pending under trust drift)", got)
	}
}
