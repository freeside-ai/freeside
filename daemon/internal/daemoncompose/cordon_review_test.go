package daemoncompose

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/contract"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
	"github.com/freeside-ai/freeside/daemon/internal/reviewstore"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

var errDaemonGone = errors.New("the daemon process that made this call is gone")

type fakeReviewRun struct {
	launched chan struct{}
	ended    chan struct{}
	result   cordon.LaunchResult
}

type fakeReviewCordon struct {
	mu               sync.Mutex
	dir              string
	runs             map[string]*fakeReviewRun
	launches         map[string]int
	configurations   map[string]domain.Digest
	noCodexCLI       bool
	noAntigravityCLI bool
	antigravityErr   error
	cancelErr        error
	antigravityHomes []cordon.AntigravityHome
}

func (c *fakeReviewCordon) launchCount(runID string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.launches[runID]
}

func (c *fakeReviewCordon) run(runID string) *fakeReviewRun {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.runs[runID]
}

func (c *fakeReviewCordon) end(runID string, result cordon.LaunchResult) {
	c.mu.Lock()
	defer c.mu.Unlock()
	run := c.runs[runID]
	select {
	case <-run.ended:
		return
	default:
	}
	run.result, run.result.Configuration = result, c.configurations[runID]
	close(run.ended)
}

type fakeReviewCordonView struct {
	cordon   *fakeReviewCordon
	gone     chan struct{}
	detached chan struct{}
}

func (v *fakeReviewCordonView) alive() error {
	select {
	case <-v.detached:
		return cordon.ErrDetached
	default:
	}
	select {
	case <-v.gone:
		return errDaemonGone
	default:
		return nil
	}
}

func (v *fakeReviewCordonView) detach() {
	select {
	case <-v.detached:
	default:
		close(v.detached)
	}
}

func (v *fakeReviewCordonView) wait(runID string, run *fakeReviewRun, cancelRun <-chan struct{}) (cordon.LaunchResult, error) {
	select {
	case <-run.ended:
		return run.result, nil
	case <-cancelRun:
		v.cordon.end(runID, cordon.LaunchResult{EndedBy: cordon.EndedByCanceled})
		<-run.ended
		return run.result, nil
	case <-v.detached:
		return cordon.LaunchResult{}, cordon.ErrDetached
	case <-v.gone:
		return cordon.LaunchResult{}, errDaemonGone
	}
}

func (v *fakeReviewCordonView) Review(ctx context.Context, req cordon.ReviewRequest) (cordon.LaunchResult, error) {
	token := req.Token.Reveal()
	defer clear(token)
	v.cordon.mu.Lock()
	v.cordon.configurations[req.RunID] = req.Configuration
	v.cordon.mu.Unlock()
	return v.launch(ctx, req.RunID, len(token) != 0 && len(req.Instructions) != 0 && len(req.Prompt) != 0 && req.Checkout != nil)
}

func (v *fakeReviewCordonView) CodexReview(ctx context.Context, req cordon.CodexReviewRequest) (cordon.LaunchResult, error) {
	if !v.HasCodexCLI() {
		return cordon.LaunchResult{}, cordon.ErrNoCodexCLI
	}
	v.cordon.mu.Lock()
	v.cordon.configurations[req.RunID] = req.Configuration
	v.cordon.mu.Unlock()
	return v.launch(ctx, req.RunID, !req.Credential.IsZero() && len(req.Instructions) != 0 && len(req.Prompt) != 0 &&
		req.Checkout != nil && len(req.Args) != 0)
}

func (v *fakeReviewCordonView) CodexReviewPaths(runID string) cordon.CodexReviewPaths {
	return cordon.CodexReviewPaths{
		Checkout: filepath.Join(v.cordon.dir, runID, "checkout"), Schema: filepath.Join(v.cordon.dir, runID, "schema.json"),
	}
}

func (v *fakeReviewCordonView) HasCodexCLI() bool { return !v.cordon.noCodexCLI }

func (v *fakeReviewCordonView) AntigravityReview(
	ctx context.Context, req cordon.AntigravityReviewRequest,
) (cordon.LaunchResult, error) {
	v.cordon.mu.Lock()
	v.cordon.antigravityHomes = append(v.cordon.antigravityHomes, req.Home)
	v.cordon.configurations[req.RunID] = req.Configuration
	err := v.cordon.antigravityErr
	v.cordon.mu.Unlock()
	if err != nil {
		return cordon.LaunchResult{}, err
	}
	return v.launch(ctx, req.RunID, req.Home != (cordon.AntigravityHome{}) && req.RequireProof && req.Model != "" &&
		len(req.Instructions) != 0 && len(req.Prompt) != 0 && req.Checkout != nil && req.DeniedMarker == "")
}

func (v *fakeReviewCordonView) HasAntigravityCLI() bool { return !v.cordon.noAntigravityCLI }

func (v *fakeReviewCordonView) AntigravityReviewMarkerPaths(runID string) []string {
	return []string{filepath.Join(v.cordon.dir, runID, "marker"), filepath.Join(v.cordon.dir, runID, "link")}
}

func (v *fakeReviewCordonView) launch(ctx context.Context, runID string, complete bool) (cordon.LaunchResult, error) {
	if err := errors.Join(v.alive(), ctx.Err()); err != nil {
		return cordon.LaunchResult{}, err
	}
	if !complete {
		return cordon.LaunchResult{}, errors.New("an incomplete review request")
	}
	v.cordon.mu.Lock()
	if _, ok := v.cordon.runs[runID]; ok {
		v.cordon.mu.Unlock()
		return cordon.LaunchResult{}, errors.New("the run is already claimed")
	}
	run := &fakeReviewRun{launched: make(chan struct{}), ended: make(chan struct{})}
	v.cordon.runs[runID] = run
	v.cordon.launches[runID]++
	close(run.launched)
	v.cordon.mu.Unlock()
	return v.wait(runID, run, ctx.Done())
}

func (v *fakeReviewCordonView) RecoverReview(_ context.Context, runID string) (cordon.LaunchResult, error) {
	if err := v.alive(); err != nil {
		return cordon.LaunchResult{}, err
	}
	run := v.cordon.run(runID)
	if run == nil {
		return cordon.LaunchResult{}, cordon.ErrNoRun
	}
	return v.wait(runID, run, nil)
}

func (v *fakeReviewCordonView) Started(_ context.Context, runID string) (bool, error) {
	if err := v.alive(); err != nil {
		return false, err
	}
	return v.cordon.run(runID) != nil, nil
}

func (v *fakeReviewCordonView) RequestCancellation(_ context.Context, runID string) error {
	if err := v.alive(); err != nil {
		return err
	}
	if v.cordon.run(runID) == nil {
		return cordon.ErrNoRun
	}
	if v.cordon.cancelErr != nil {
		return v.cordon.cancelErr
	}
	v.cordon.end(runID, cordon.LaunchResult{EndedBy: cordon.EndedByCanceled})
	return nil
}

func (v *fakeReviewCordonView) ReleaseFinished(_ context.Context, runIDs []string) error {
	if err := v.alive(); err != nil {
		return err
	}
	v.cordon.mu.Lock()
	defer v.cordon.mu.Unlock()
	for _, runID := range runIDs {
		if run := v.cordon.runs[runID]; run != nil {
			select {
			case <-run.ended:
				delete(v.cordon.runs, runID)
			default:
			}
		}
	}
	return nil
}

func (v *fakeReviewCordonView) ReviewInputDir(runID string) string {
	return filepath.Join(v.cordon.dir, runID, "inputs")
}

type mortalReviewJournal struct {
	reviewjournal.Journal
	gone chan struct{}
}

func (j mortalReviewJournal) alive() error {
	select {
	case <-j.gone:
		return errDaemonGone
	default:
		return nil
	}
}

func (j mortalReviewJournal) PutCodexReviewOutcome(ctx context.Context, id string, outcome reviewjournal.CodexReviewSourceOutcome) error {
	if err := j.alive(); err != nil {
		return err
	}
	return j.Journal.PutCodexReviewOutcome(ctx, id, outcome)
}

func (j mortalReviewJournal) MarkCodexReviewOutcomeReady(ctx context.Context, id string) error {
	if err := j.alive(); err != nil {
		return err
	}
	return j.Journal.MarkCodexReviewOutcomeReady(ctx, id)
}

const (
	antigravityTestIdentity   domain.AuthIdentityID     = "auth-agy"
	antigravityTestEnrollment domain.ClientEnrollmentID = "enroll-agy"
)

var cordonedReviewTestNow = time.Date(2026, 12, 10, 12, 1, 0, 0, time.UTC)

type reviewInstructionBlobs map[domain.Digest][]byte

func (b reviewInstructionBlobs) Open(digest domain.Digest) (io.ReadCloser, error) {
	body, ok := b[digest]
	if !ok {
		return nil, os.ErrNotExist
	}
	return io.NopCloser(bytes.NewReader(body)), nil
}

type cordonedReviewHarness struct {
	vendor     domain.AgentVendor
	cordon     *fakeReviewCordon
	dbPath     string
	st         *store.Store
	admissions *admittedReviews
	publicErr  error
	journal    reviewjournal.Journal
	blobs      reviewInstructionBlobs
	gone       chan struct{}
	view       *fakeReviewCordonView
	source     *cordonedReviewSource
	scenarios  map[domain.InvocationID]contract.Scenario
}

var _ contract.ReviewSourceHarness = (*cordonedReviewHarness)(nil)

func newCordonedReviewHarness(t *testing.T) contract.ReviewSourceHarness {
	return newVendorCordonedReviewHarness(t, domain.AgentVendorClaude)
}

func newCordonedCodexReviewHarness(t *testing.T) contract.ReviewSourceHarness {
	return newVendorCordonedReviewHarness(t, domain.AgentVendorCodex)
}

func newCordonedAntigravityReviewHarness(t *testing.T) contract.ReviewSourceHarness {
	return newVendorCordonedReviewHarness(t, domain.AgentVendorAntigravity)
}

type admittedReviews struct {
	mu   sync.Mutex
	byID map[domain.InvocationID]domain.ReviewAdmission
}

func (a *admittedReviews) put(admission domain.ReviewAdmission) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.byID[admission.InvocationID] = admission
}

func (a *admittedReviews) get(_ context.Context, id domain.InvocationID) (domain.ReviewAdmission, bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	admission, ok := a.byID[id]
	return admission, ok, nil
}

func newVendorCordonedReviewHarness(t *testing.T, vendor domain.AgentVendor) *cordonedReviewHarness {
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	st := storetest.Open(t, dbPath, store.Options{})
	h := &cordonedReviewHarness{
		vendor: vendor, dbPath: dbPath, st: st,
		admissions: &admittedReviews{byID: map[domain.InvocationID]domain.ReviewAdmission{}},
		cordon: &fakeReviewCordon{
			dir: t.TempDir(), runs: map[string]*fakeReviewRun{},
			launches: map[string]int{}, configurations: map[string]domain.Digest{},
		},
		journal:   reviewstore.New(st),
		blobs:     reviewInstructionBlobs{},
		scenarios: map[domain.InvocationID]contract.Scenario{},
	}
	if vendor == domain.AgentVendorAntigravity {
		seedAntigravityEnrollment(t, st, antigravityTestIdentity, antigravityTestEnrollment, cordonedReviewTestNow.Add(-time.Hour),
			domain.AntigravityCallReview)
	}
	h.Restart(t)
	return h
}

func (h *cordonedReviewHarness) Prepare(t *testing.T, id domain.InvocationID, scenario contract.Scenario) exec.ReviewRequest {
	body, instructions, err := exec.ComposeCodexReviewInstructions(exec.ReviewHostInstructionInput{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	h.blobs[instructions.ResultDigest] = body
	admission := fake.ReviewAdmission(domain.RoleReviewer, "run-1", id)
	admission.RunnerClass, admission.ExecutionHostID = domain.BackendCordonedHostProcess, domain.DaemonHostID
	if h.vendor == domain.AgentVendorAntigravity {
		admission.AuthIdentityID, admission.AgentBinding.EnrollmentID = antigravityTestIdentity, antigravityTestEnrollment
		admission.AgentBinding.HarnessClient = domain.HarnessClientAntigravityCLI
		admission.AgentBinding.RouteModelID, admission.AgentBinding.NativeEffort = "gemini-4-neon-high", "high"
	}
	h.admissions.put(admission)
	h.scenarios[id] = scenario
	return exec.ReviewRequest{
		RunID: "run-1", Round: 1, Repo: "owner/repo", RepositoryID: 42,
		BaseRef: "main", BaseSHA: strings.Repeat("a", 40), HeadSHA: strings.Repeat("c", 40),
		Workspace: t.TempDir(), Verification: exec.ReviewVerificationEvidence{
			Outcome:                domain.VerificationPassed,
			RecipeDigest:           domain.Digest("sha256:" + strings.Repeat("c", 64)),
			EvidenceSnapshotDigest: domain.Digest("sha256:" + strings.Repeat("d", 64)),
		}, Instructions: instructions, RequestedAt: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC),
		Admission: admission,
	}
}

func (h *cordonedReviewHarness) Source() exec.ReviewSource { return h.source }

func (h *cordonedReviewHarness) Restart(t *testing.T) exec.ReviewSource {
	if h.gone != nil {
		h.kill()
	}
	h.gone = make(chan struct{})
	h.view = &fakeReviewCordonView{cordon: h.cordon, gone: h.gone, detached: make(chan struct{})}
	token, err := runnerio.NewSetupToken([]byte("sk-ant-oat-" + strings.Repeat("x", 40)))
	if err != nil {
		t.Fatal(err)
	}
	now := func() time.Time { return cordonedReviewTestNow }
	vendor := map[domain.AgentVendor]cordonedReviewVendor{
		domain.AgentVendorClaude: claudeCordonedReview, domain.AgentVendorCodex: codexCordonedReview,
		domain.AgentVendorAntigravity: antigravityCordonedReview,
	}[h.vendor]
	access := testCodexAccessSnapshot(t)
	source, err := newCordonedReviewSource(cordonedReviewConfig{
		vendor: vendor, codexIdentity: fake.ReviewAdmission(domain.RoleReviewer, "run-1", "review-0").AuthIdentityID,
		codexAccess: func(context.Context, domain.RunID, *credential.CodexAdmissionGeneration) (runnerio.CodexAccessSnapshot, error) {
			return access, nil
		},
		antigravity: &antigravityReviews{
			homes: antigravityHomes{store: h.st, now: now}, admitted: h.admissions.get,
			public: func(context.Context, int64) error { return h.publicErr },
		},
		backend:   h.view,
		journal:   mortalReviewJournal{Journal: h.journal, gone: h.gone},
		artifacts: h.blobs,
		readToken: func(context.Context, domain.ClientEnrollmentID, int) (runnerio.SetupToken, error) {
			return token, nil
		},
		prove:               func(context.Context) error { return nil },
		settle:              func(context.Context, error) error { return nil },
		configurationDigest: domain.Digest(contentaddr.Sum([]byte("cordoned review configuration"))),
		updateDrainInForce: func(ctx context.Context) (bool, error) {
			var draining bool
			err := h.st.Read(ctx, func(tx *store.ReadTx) error {
				drain, err := tx.UpdateDrainInForce(ctx)
				if err != nil {
					return err
				}
				draining = drain != nil
				return nil
			})
			return draining, err
		},
		now:    now,
		logger: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	h.source = source
	return source
}

func (h *cordonedReviewHarness) kill() {
	select {
	case <-h.gone:
	default:
		close(h.gone)
	}
}

func (h *cordonedReviewHarness) AwaitReady(t *testing.T, id domain.InvocationID) {
	waitFor(t, "the cordoned review's launch", func() bool {
		run := h.cordon.run(cordonedReviewRunID(id))
		return run != nil
	})
}

func (h *cordonedReviewHarness) Finish(t *testing.T, id domain.InvocationID) {
	runID := cordonedReviewRunID(id)
	h.AwaitReady(t, id)
	transcript := filepath.Join(h.cordon.dir, runID+".jsonl")
	writeTranscript := func(lines ...string) {
		if err := os.WriteFile(transcript, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	initLine := `{"type":"system","subtype":"init","mcp_servers":[],"plugins":[]}`
	success := `{"type":"result","subtype":"success","is_error":false,"structured_output":{"findings":[]},` +
		`"usage":{"input_tokens":3,"output_tokens":2}}`
	failure := []string{initLine, `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"failed"}`}
	switch h.vendor {
	case domain.AgentVendorClaude:
	case domain.AgentVendorAntigravity:
		initLine = `{"event":"init","conversation_id":"c","init":{"model":"gemini-4-neon-high","tools":["run_command"]}}`
		success = `{"event":"result","result":{"conversation_id":"c","num_turns":1,"response":"done","status":"SUCCESS",` +
			`"structured_output":{"findings":[]},"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}}`
		failure = []string{initLine, `{"event":"result","result":{"conversation_id":"c","status":"ERROR","error":"failed"}}`}
	case domain.AgentVendorCodex:
		initLine = `{"type":"thread.started","thread_id":"t"}` + "\n" + `{"type":"turn.started"}`
		success = `{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":"{\"findings\":[]}"}}` + "\n" +
			`{"type":"turn.completed","usage":{"input_tokens":3,"cached_input_tokens":0,"output_tokens":2}}`
		failure = []string{initLine, `{"type":"error","message":"failed"}`, `{"type":"turn.failed","error":{"message":"failed"}}`}
	}
	switch h.scenarios[id].Outcome {
	case contract.OutcomeComplete:
		writeTranscript(initLine, success)
		h.cordon.end(runID, cordon.LaunchResult{EndedBy: cordon.EndedByExited, TranscriptPath: transcript})
		h.awaitOutcome(t, id)
	case contract.OutcomeFail:
		writeTranscript(failure...)
		h.cordon.end(runID, cordon.LaunchResult{EndedBy: cordon.EndedByExited, ExitCode: 1, TranscriptPath: transcript})
		h.awaitOutcome(t, id)
	case contract.OutcomeCrashBeforeResult:
		h.kill()
		h.cordon.end(runID, cordon.LaunchResult{EndedBy: cordon.EndedByLost})
	case contract.OutcomeCrashAfterResult:
		h.kill()
		writeTranscript(initLine, success)
		h.cordon.end(runID, cordon.LaunchResult{EndedBy: cordon.EndedByExited, TranscriptPath: transcript})
	}
}

func (h *cordonedReviewHarness) endWith(t *testing.T, id domain.InvocationID, status int, line string) {
	t.Helper()
	runID := cordonedReviewRunID(id)
	transcript := filepath.Join(h.cordon.dir, runID+".jsonl")
	if err := os.WriteFile(transcript, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.cordon.end(runID, cordon.LaunchResult{EndedBy: cordon.EndedByExited, ExitCode: status, TranscriptPath: transcript})
}

func (h *cordonedReviewHarness) awaitOutcome(t *testing.T, id domain.InvocationID) {
	waitFor(t, "the cordoned review's outcome", func() bool {
		_, ready, err := h.journal.GetCodexReviewOutcome(t.Context(), string(id))
		return err == nil && ready
	})
}

func (h *cordonedReviewHarness) AuthorityRejectionComplete(t *testing.T, id domain.InvocationID) error {
	h.awaitOutcome(t, id)
	if h.cordon.run(cordonedReviewRunID(id)) != nil {
		return errors.New("the rejected review's cordoned run wasn't released")
	}
	return nil
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestCordonedReviewSourceContract(t *testing.T) {
	t.Parallel()
	for vendor, harness := range map[string]func(*testing.T) contract.ReviewSourceHarness{
		"claude": newCordonedReviewHarness, "codex": newCordonedCodexReviewHarness,
		"antigravity": newCordonedAntigravityReviewHarness,
	} {
		t.Run(vendor, func(t *testing.T) {
			t.Parallel()
			contract.RunReviewSourceContract(t, contract.ReviewSourceFactory{
				New: harness,
				KnownDivergences: []contract.KnownDivergence{
					{Case: contract.ReviewCaseCrashBeforeResult, Issue: 663, Failure: "Inspect after crash-before-result = \"running\", want StatusGone"},
					{Case: contract.ReviewCaseCrashAfterResult, Issue: 664, Failure: "Inspect after crash-after-result = \"running\", want StatusGone"},
				},
			})
		})
	}
}

func TestCordonedReviewStartFailureEndsTheReviewUnlessItIsTransient(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newCordonedReviewHarness(t).(*cordonedReviewHarness)
	assertEnded := func(id domain.InvocationID) {
		t.Helper()
		outcome, ready, err := h.journal.GetCodexReviewOutcome(ctx, string(id))
		if err != nil || !ready || outcome.FailureClass != domain.ReviewFailureConfiguration {
			t.Fatalf("%s outcome = %+v, ready %t, %v; want a ready configuration failure", id, outcome, ready, err)
		}
		if h.cordon.run(cordonedReviewRunID(id)) != nil {
			t.Fatalf("%s launched a run", id)
		}
	}

	tokenless := domain.InvocationID("review-tokenless")
	h.source.cfg.readToken = func(context.Context, domain.ClientEnrollmentID, int) (runnerio.SetupToken, error) {
		return runnerio.SetupToken{}, errors.New("the generation's setup token is gone")
	}
	req := h.Prepare(t, tokenless, contract.Scenario{})
	if err := h.source.RequestReview(ctx, tokenless, req); exec.ClassifyReviewSourceFailure(err) != domain.ReviewFailureConfiguration {
		t.Fatalf("request = %v, want a configuration failure", err)
	}
	assertEnded(tokenless)
	if err := h.source.start(ctx, tokenless, req); err != nil {
		t.Fatalf("start over a recorded outcome = %v", err)
	}
	assertEnded(tokenless)

	h.Restart(t)
	unproven := domain.InvocationID("review-unproven")
	h.source.cfg.prove = func(context.Context) error { return errors.New("the probe timed out") }
	if err := h.source.RequestReview(ctx, unproven, h.Prepare(t, unproven, contract.Scenario{})); exec.ClassifyReviewSourceFailure(err) != domain.ReviewFailureTransient {
		t.Fatalf("request = %v, want a transient failure", err)
	}
	if _, _, err := h.journal.GetCodexReviewOutcome(ctx, string(unproven)); !errors.Is(err, reviewjournal.ErrCodexReviewOutcomeNotFound) {
		t.Fatalf("a transient start failure recorded an outcome: %v", err)
	}
	h.source.cfg.prove = func(context.Context) error { return nil }
	h.source.cfg.admit = func(context.Context, exec.ReviewRequest) error { return errors.New("the adapter lost its coverage") }
	if _, err := h.source.Inspect(ctx, unproven); exec.ClassifyReviewSourceFailure(err) != domain.ReviewFailureConfiguration {
		t.Fatalf("relaunch = %v, want a configuration failure", err)
	}
	assertEnded(unproven)

	retried := domain.InvocationID("review-retried")
	h.source.cfg.admit = nil
	h.source.cfg.prove = func(context.Context) error { return errors.New("the probe timed out") }
	if err := h.source.RequestReview(ctx, retried, h.Prepare(t, retried, contract.Scenario{})); err == nil {
		t.Fatal("request with a failing probe succeeded")
	}
	h.source.cfg.prove = func(context.Context) error { return nil }
	if status, err := h.source.Inspect(ctx, retried); err != nil || status != exec.StatusRunning {
		t.Fatalf("relaunch = %s, %v; want running", status, err)
	}
	h.AwaitReady(t, retried)
}

type heldReviewCordonView struct {
	*fakeReviewCordonView
	held chan struct{}
}

func (v heldReviewCordonView) Review(ctx context.Context, req cordon.ReviewRequest) (cordon.LaunchResult, error) {
	<-v.held
	return v.fakeReviewCordonView.Review(ctx, req)
}

func TestCordonedReviewStoppedBeforeItsRunExistsNeverLaunches(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newCordonedReviewHarness(t).(*cordonedReviewHarness)
	held := make(chan struct{})
	h.source.cfg.backend = heldReviewCordonView{fakeReviewCordonView: h.source.cfg.backend.(*fakeReviewCordonView), held: held}
	id := domain.InvocationID("review-stopped-early")
	if err := h.source.RequestReview(ctx, id, h.Prepare(t, id, contract.Scenario{})); err != nil {
		t.Fatal(err)
	}
	if err := h.source.CancelReview(ctx, id); err != nil {
		t.Fatalf("cancel = %v", err)
	}
	close(held)
	if err := h.AuthorityRejectionComplete(t, id); err != nil {
		t.Fatal(err)
	}
	outcome, _, err := h.journal.GetCodexReviewOutcome(ctx, string(id))
	if err != nil || outcome.Failure != "review stopped by task cancellation" {
		t.Fatalf("outcome = %+v, %v; want the cancellation's outcome", outcome, err)
	}
}

func TestReviewSourceByClassFailsClosedOnAnUnreadAdmission(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newCordonedReviewHarness(t).(*cordonedReviewHarness)
	id := domain.InvocationID("review-dispatched")
	if err := h.source.RequestReview(ctx, id, h.Prepare(t, id, contract.Scenario{})); err != nil {
		t.Fatal(err)
	}
	var (
		cordoned = fake.ReviewAdmission(domain.RoleReviewer, "run-1", id)
		found    bool
		readErr  error
	)
	cordoned.RunnerClass, cordoned.ExecutionHostID = domain.BackendCordonedHostProcess, domain.DaemonHostID
	byClass := &reviewSourceByClass{
		warded: fake.NewReviewSource(), cordoned: h.source,
		admission: func(context.Context, domain.InvocationID) (domain.ReviewAdmission, bool, error) {
			return cordoned, found, readErr
		},
	}
	for _, tc := range []struct {
		name    string
		found   bool
		readErr error
		warded  bool
	}{
		{name: "unread admission", readErr: errors.New("database is locked")},
		{name: "cordoned admission", found: true},
		{name: "no admission", warded: true},
	} {
		found, readErr = tc.found, tc.readErr
		_, err := byClass.Inspect(ctx, id)
		reachedWard := errors.Is(err, exec.ErrUnknownInvocation)
		if reachedWard != tc.warded {
			t.Fatalf("%s: inspect = %v, reached the warded source %t; want %t", tc.name, err, reachedWard, tc.warded)
		}
		if tc.readErr != nil && exec.ClassifyReviewSourceFailure(err) != domain.ReviewFailureTransient {
			t.Fatalf("%s: inspect = %v, want a transient failure", tc.name, err)
		}
	}
}

func testCodexAccessSnapshot(t *testing.T) runnerio.CodexAccessSnapshot {
	t.Helper()
	payload := base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, `{"exp":%d}`, time.Now().Add(4*time.Hour).Unix()))
	snapshot, err := runnerio.NewCodexAccessSnapshot(fmt.Appendf(nil,
		`{"auth_mode":"chatgpt","OPENAI_API_KEY":null,"tokens":{"id_token":"fixture-id","access_token":"h.%s.s","refresh_token":""}}`,
		payload))
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func TestCordonedCodexReviewRefusesBeforeItLaunches(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		setup func(*cordonedReviewHarness)
		want  domain.ReviewFailureClass
	}{
		"no pinned Codex CLI": {
			setup: func(h *cordonedReviewHarness) { h.cordon.noCodexCLI = true },
			want:  domain.ReviewFailureConfiguration,
		},
		"another identity's admission": {
			setup: func(h *cordonedReviewHarness) { h.source.cfg.codexIdentity = "another-identity" },
			want:  domain.ReviewFailureConfiguration,
		},
		"a snapshot that won't cover the review": {
			setup: func(h *cordonedReviewHarness) {
				h.source.cfg.codexAccess = func(context.Context, domain.RunID, *credential.CodexAdmissionGeneration) (runnerio.CodexAccessSnapshot, error) {
					return runnerio.CodexAccessSnapshot{}, fmt.Errorf("%w: the access token expires too soon", runnerio.ErrInvalidCodexReviewSpec)
				}
			},
			want: domain.ReviewFailureConfiguration,
		},
		"a refresh that didn't finish": {
			setup: func(h *cordonedReviewHarness) {
				h.source.cfg.codexAccess = func(context.Context, domain.RunID, *credential.CodexAdmissionGeneration) (runnerio.CodexAccessSnapshot, error) {
					return runnerio.CodexAccessSnapshot{}, errors.New("the identity lease is held")
				}
			},
			want: domain.ReviewFailureTransient,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			h := newCordonedCodexReviewHarness(t).(*cordonedReviewHarness)
			tc.setup(h)
			id := domain.InvocationID("review-refused")
			err := h.source.RequestReview(ctx, id, h.Prepare(t, id, contract.Scenario{}))
			if got := exec.ClassifyReviewSourceFailure(err); got != tc.want {
				t.Fatalf("request = %v (%s), want a %s failure", err, got, tc.want)
			}
			if h.cordon.run(cordonedReviewRunID(id)) != nil {
				t.Fatal("the refused review launched a run")
			}
			outcome, ready, err := h.journal.GetCodexReviewOutcome(ctx, string(id))
			if tc.want == domain.ReviewFailureTransient {
				if !errors.Is(err, reviewjournal.ErrCodexReviewOutcomeNotFound) {
					t.Fatalf("a transient refusal recorded an outcome: %+v, %v", outcome, err)
				}
				return
			}
			if err != nil || !ready || outcome.FailureClass != tc.want {
				t.Fatalf("outcome = %+v, ready %t, %v; want a ready %s failure", outcome, ready, err, tc.want)
			}
		})
	}
}

const codexReviewThread = `{"type":"thread.started","thread_id":"t"}` + "\n" + `{"type":"turn.started"}` + "\n"

func codexReviewAnswer(t *testing.T, message string) string {
	t.Helper()
	text, err := json.Marshal(message)
	if err != nil {
		t.Fatal(err)
	}
	return codexReviewThread + `{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":` + string(text) + "}}\n" +
		`{"type":"turn.completed","usage":{"input_tokens":3,"cached_input_tokens":0,"output_tokens":2}}`
}

func TestCodexReviewRecoveredAfterARestartKeepsOnlyItsOwnAnswer(t *testing.T) {
	t.Parallel()
	finding := `{"findings":[{"severity":"P1","location":{"path":"a.go","start_line":3,"end_line":4},"explanation":"The loop reads past the end."}]}`
	for name, tc := range map[string]struct {
		answer        func(*testing.T) string
		configuration domain.Digest
		status        int
		findings      int
		failure       domain.ReviewFailureClass
	}{
		"a finding":       {answer: func(t *testing.T) string { return codexReviewAnswer(t, finding) }, findings: 1},
		"an empty result": {answer: func(t *testing.T) string { return codexReviewAnswer(t, `{"findings":[]}`) }},
		"an answer from another configuration": {
			answer:        func(t *testing.T) string { return codexReviewAnswer(t, `{"findings":[]}`) },
			configuration: "sha256:another-build", failure: domain.ReviewFailureTransient,
		},
		"a malformed answer": {
			answer: func(t *testing.T) string { return codexReviewAnswer(t, `no findings`) }, failure: domain.ReviewFailureContradiction,
		},
		"no answer": {
			answer:  func(*testing.T) string { return codexReviewThread + `{"type":"turn.completed","usage":{}}` },
			failure: domain.ReviewFailureContradiction,
		},
		"a failed exit": {
			answer: func(t *testing.T) string { return codexReviewAnswer(t, `{"findings":[]}`) }, status: 1,
			failure: domain.ReviewFailureTransient,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			h := newCordonedCodexReviewHarness(t).(*cordonedReviewHarness)
			id := domain.InvocationID("review-recovered")
			req := h.Prepare(t, id, contract.Scenario{})
			if err := h.source.RequestReview(ctx, id, req); err != nil {
				t.Fatal(err)
			}
			h.AwaitReady(t, id)
			h.kill()
			if tc.configuration != "" {
				h.cordon.configurations[cordonedReviewRunID(id)] = tc.configuration
			}
			h.endWith(t, id, tc.status, tc.answer(t))
			source := h.Restart(t)
			if _, err := source.Poll(ctx, id); !errors.Is(err, exec.ErrResultNotReady) {
				t.Fatalf("poll before recovery = %v, want no result", err)
			}
			if _, err := source.Inspect(ctx, id); err != nil {
				t.Fatal(err)
			}
			h.awaitOutcome(t, id)
			result, err := source.Poll(ctx, id)
			if tc.failure != "" {
				if got := exec.ClassifyReviewSourceFailure(err); !errors.Is(err, exec.ErrNoResult) || got != tc.failure {
					t.Fatalf("poll = %+v, %v (%s); want no result and a %s failure", result, err, got, tc.failure)
				}
				return
			}
			if err != nil || len(result.Findings) != tc.findings || result.InvocationID != id ||
				result.BaseSHA != req.BaseSHA || result.HeadSHA != req.HeadSHA ||
				result.ConfigurationDigest != h.source.cfg.configurationDigest || !result.Admission.Equal(req.Admission) {
				t.Fatalf("poll = %+v, %v; want %d findings bound to the admitted request", result, err, tc.findings)
			}
		})
	}
}

type unendedReviewCordonView struct {
	*fakeReviewCordonView
	ended *atomic.Bool
}

func (v unendedReviewCordonView) ReleaseFinished(ctx context.Context, runIDs []string) error {
	if !v.ended.Load() {
		return nil
	}
	return v.fakeReviewCordonView.ReleaseFinished(ctx, runIDs)
}

func TestCodexReviewAnswerStaysUnavailableUntilItsRunIsProvedEnded(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newCordonedCodexReviewHarness(t).(*cordonedReviewHarness)
	var ended atomic.Bool
	unproved := func() {
		h.source.cfg.backend = unendedReviewCordonView{fakeReviewCordonView: h.source.cfg.backend.(*fakeReviewCordonView), ended: &ended}
	}
	unproved()
	id := domain.InvocationID("review-unproved")
	if err := h.source.RequestReview(ctx, id, h.Prepare(t, id, contract.Scenario{})); err != nil {
		t.Fatal(err)
	}
	h.AwaitReady(t, id)
	h.endWith(t, id, 0, codexReviewAnswer(t, `{"findings":[]}`))
	waitFor(t, "the stored answer", func() bool {
		outcome, _, err := h.journal.GetCodexReviewOutcome(ctx, string(id))
		return err == nil && outcome.Result != nil && !h.source.isRunning(id)
	})
	if result, err := h.source.Poll(ctx, id); !errors.Is(err, exec.ErrResultNotReady) {
		t.Fatalf("poll with the run unproved = %+v, %v; want no result", result, err)
	}
	h.Restart(t)
	unproved()
	if _, err := h.source.Inspect(ctx, id); !errors.Is(err, errCordonedReviewRunNotEnded) {
		t.Fatalf("inspect after a restart with the run unproved = %v, want it held", err)
	}
	if result, err := h.source.Poll(ctx, id); !errors.Is(err, exec.ErrResultNotReady) {
		t.Fatalf("poll after a restart with the run unproved = %+v, %v; want no result", result, err)
	}
	ended.Store(true)
	waitFor(t, "the proved release", func() bool {
		status, err := h.source.Inspect(ctx, id)
		return err == nil && status == exec.StatusCompleted
	})
	result, err := h.source.Poll(ctx, id)
	if err != nil || result.InvocationID != id {
		t.Fatalf("poll after the release = %+v, %v; want the one stored answer", result, err)
	}
}

func TestCordonedReviewSourceHoldsCompletedReviewUntilDrainLifts(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newCordonedReviewHarness(t).(*cordonedReviewHarness)
	id := domain.InvocationID("inv-kept-review")
	req := h.Prepare(t, id, contract.Scenario{Outcome: contract.OutcomeCrashAfterResult})
	if err := h.Source().RequestReview(ctx, id, req); err != nil {
		t.Fatalf("RequestReview: %v", err)
	}
	runID := cordonedReviewRunID(id)
	h.Finish(t, id)

	var hold atomic.Bool
	hold.Store(true)
	candidate := h.Restart(t).(*cordonedReviewSource)
	candidate.cfg.holdBeforeLift = &hold

	if _, err := candidate.Inspect(ctx, id); err == nil || !strings.Contains(err.Error(), "until the update drain lifts") {
		t.Fatalf("Inspect while held before lift = %v, want pre-lift hold refusal", err)
	}
	if h.cordon.run(runID) == nil {
		t.Fatal("kept cordoned review run was released before the update drain lifted")
	}
	cordonRoot, err := os.OpenRoot(h.cordon.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cordonRoot.Close() }()
	beforeBytes, err := cordonRoot.ReadFile(runID + ".jsonl")
	if err != nil {
		t.Fatalf("kept review transcript missing before lift: %v", err)
	}

	winner := h.Restart(t)
	waitFor(t, "the winning build to collect the kept review once", func() bool {
		status, err := winner.Inspect(ctx, id)
		return err == nil && status == exec.StatusCompleted
	})
	result, err := winner.Poll(ctx, id)
	if err != nil {
		t.Fatalf("Poll collected review: %v", err)
	}
	if result.InvocationID != id {
		t.Fatalf("collected review invocation = %s, want %s", result.InvocationID, id)
	}
	if h.cordon.run(runID) != nil {
		t.Fatal("kept review run was not released after the winning build collected it")
	}
	if len(beforeBytes) == 0 {
		t.Fatal("kept review transcript was empty")
	}
}

func TestCordonedReviewConfigurationGateAppliesToAllVendors(t *testing.T) {
	t.Parallel()
	vendors := map[string]func(*testing.T) contract.ReviewSourceHarness{
		"claude":      newCordonedReviewHarness,
		"codex":       newCordonedCodexReviewHarness,
		"antigravity": newCordonedAntigravityReviewHarness,
	}
	for vendorName, newHarness := range vendors {
		t.Run(vendorName, func(t *testing.T) {
			t.Parallel()
			for caseName, tc := range map[string]struct {
				overrideConfig bool
				configuration  domain.Digest
				wantTransient  bool
			}{
				"matching launch configuration": {},
				"different launch configuration": {
					overrideConfig: true,
					configuration:  "sha256:another-build",
					wantTransient:  true,
				},
				"missing launch configuration": {
					overrideConfig: true,
					configuration:  "",
					wantTransient:  true,
				},
			} {
				t.Run(caseName, func(t *testing.T) {
					t.Parallel()
					ctx := t.Context()
					h := newHarness(t).(*cordonedReviewHarness)
					id := domain.InvocationID("review-cfg-" + vendorName)
					req := h.Prepare(t, id, contract.Scenario{Outcome: contract.OutcomeCrashAfterResult})
					if err := h.source.RequestReview(ctx, id, req); err != nil {
						t.Fatal(err)
					}
					h.AwaitReady(t, id)
					wantDigest := h.source.cfg.configurationDigest
					runID := cordonedReviewRunID(id)
					h.cordon.mu.Lock()
					recorded := h.cordon.configurations[runID]
					if tc.overrideConfig {
						h.cordon.configurations[runID] = tc.configuration
					}
					h.cordon.mu.Unlock()
					if recorded != wantDigest {
						t.Fatalf("recorded launch configuration = %q, want %q", recorded, wantDigest)
					}
					h.Finish(t, id)
					source := h.Restart(t)
					if _, err := source.Inspect(ctx, id); err != nil {
						t.Fatal(err)
					}
					h.awaitOutcome(t, id)
					result, err := source.Poll(ctx, id)
					if tc.wantTransient {
						if got := exec.ClassifyReviewSourceFailure(err); !errors.Is(err, exec.ErrNoResult) || got != domain.ReviewFailureTransient {
							t.Fatalf("poll = %+v, %v (%s); want transient failure", result, err, got)
						}
						return
					}
					if err != nil || result.ConfigurationDigest != wantDigest {
						t.Fatalf("poll = %+v, %v; want configuration %q", result, err, wantDigest)
					}
				})
			}
		})
	}
}

func TestCordonedReviewDetachWritesNoOutcomeAndSurvivesRestart(t *testing.T) {
	t.Parallel()
	vendors := map[string]func(*testing.T) contract.ReviewSourceHarness{
		"claude":      newCordonedReviewHarness,
		"codex":       newCordonedCodexReviewHarness,
		"antigravity": newCordonedAntigravityReviewHarness,
	}
	for vendorName, newHarness := range vendors {
		t.Run(vendorName, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			h := newHarness(t).(*cordonedReviewHarness)
			id := domain.InvocationID("review-detach-" + vendorName)
			req := h.Prepare(t, id, contract.Scenario{Outcome: contract.OutcomeComplete})
			if err := h.source.RequestReview(ctx, id, req); err != nil {
				t.Fatal(err)
			}
			h.AwaitReady(t, id)
			runID := cordonedReviewRunID(id)

			h.view.detach()
			waitFor(t, "the detached review goroutine to exit", func() bool {
				return !h.source.isRunning(id)
			})
			if outcome, ready, err := h.journal.GetCodexReviewOutcome(ctx, string(id)); !errors.Is(err, reviewjournal.ErrCodexReviewOutcomeNotFound) {
				t.Fatalf("outcome after detach = %+v, ready %t, %v; want no outcome written", outcome, ready, err)
			}
			select {
			case <-h.cordon.run(runID).ended:
				t.Fatal("detached review run was ended or canceled on shutdown")
			default:
			}

			restarted := h.Restart(t)
			status, err := restarted.Inspect(ctx, id)
			if err != nil || status != exec.StatusRunning {
				t.Fatalf("Inspect after restart = %s, %v; want running", status, err)
			}
			select {
			case <-h.cordon.run(runID).ended:
				t.Fatal("restarted Inspect canceled the detached review run")
			default:
			}

			h.Finish(t, id)
			result, err := restarted.Poll(ctx, id)
			if err != nil || result.InvocationID != id {
				t.Fatalf("Poll after recovery = %+v, %v; want completed review %s", result, err, id)
			}
		})
	}
}

func (h *cordonedReviewHarness) endCleanWithoutWaitingReady(t *testing.T, id domain.InvocationID) {
	t.Helper()
	runID := cordonedReviewRunID(id)
	h.AwaitReady(t, id)
	transcript := filepath.Join(h.cordon.dir, runID+".jsonl")
	var lines []string
	switch h.vendor {
	case domain.AgentVendorClaude:
		lines = []string{
			`{"type":"system","subtype":"init","mcp_servers":[],"plugins":[]}`,
			`{"type":"result","subtype":"success","is_error":false,"structured_output":{"findings":[]},"usage":{"input_tokens":3,"output_tokens":2}}`,
		}
	case domain.AgentVendorAntigravity:
		lines = []string{
			`{"event":"init","conversation_id":"c","init":{"model":"gemini-4-neon-high","tools":["run_command"]}}`,
			`{"event":"result","result":{"conversation_id":"c","num_turns":1,"response":"done","status":"SUCCESS","structured_output":{"findings":[]},"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}}`,
		}
	case domain.AgentVendorCodex:
		lines = []string{
			`{"type":"thread.started","thread_id":"t"}`,
			`{"type":"turn.started"}`,
			`{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":"{\"findings\":[]}"}}`,
			`{"type":"turn.completed","usage":{"input_tokens":3,"cached_input_tokens":0,"output_tokens":2}}`,
		}
	}
	if err := os.WriteFile(transcript, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.cordon.end(runID, cordon.LaunchResult{EndedBy: cordon.EndedByExited, TranscriptPath: transcript})
}

func TestCordonedReviewFinishedUnderDrainStaysRecoverableUntilLiftOrRollback(t *testing.T) {
	t.Parallel()
	vendors := map[string]func(*testing.T) contract.ReviewSourceHarness{
		"claude":      newCordonedReviewHarness,
		"codex":       newCordonedCodexReviewHarness,
		"antigravity": newCordonedAntigravityReviewHarness,
	}
	recordDrain := func(t *testing.T, st *store.Store, state domain.UpdateDrainState, at time.Time) {
		t.Helper()
		if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
			return tx.RecordUpdateDrainTransition(t.Context(), domain.UpdateDrainTransition{
				State:      state,
				Build:      domain.Digest(contentaddr.Sum([]byte("build-a"))),
				OccurredAt: at,
			})
		}); err != nil {
			t.Fatal(err)
		}
	}
	for vendorName, newHarness := range vendors {
		t.Run(vendorName+"/collect after drain lifts", func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			h := newHarness(t).(*cordonedReviewHarness)
			id := domain.InvocationID("review-drain-lift-" + vendorName)
			req := h.Prepare(t, id, contract.Scenario{Outcome: contract.OutcomeComplete})
			if err := h.source.RequestReview(ctx, id, req); err != nil {
				t.Fatal(err)
			}
			h.AwaitReady(t, id)
			runID := cordonedReviewRunID(id)
			recordDrain(t, h.st, domain.UpdateDrainDraining, cordonedReviewTestNow)

			h.endCleanWithoutWaitingReady(t, id)
			waitFor(t, "outcome persisted while draining", func() bool {
				_, ready, err := h.journal.GetCodexReviewOutcome(ctx, string(id))
				return err == nil && !ready && !h.source.isRunning(id)
			})
			if h.cordon.run(runID) == nil {
				t.Fatal("finished review run directory was released while an update drain was in force")
			}
			if _, err := h.source.Poll(ctx, id); !errors.Is(err, exec.ErrResultNotReady) {
				t.Fatalf("Poll while draining = %v, want ErrResultNotReady", err)
			}

			recordDrain(t, h.st, domain.UpdateDrainLifted, cordonedReviewTestNow.Add(time.Second))
			status, err := h.source.Inspect(ctx, id)
			if err != nil || status != exec.StatusCompleted {
				t.Fatalf("Inspect after drain canceled = %s, %v; want completed", status, err)
			}
			result, err := h.source.Poll(ctx, id)
			if err != nil || result.InvocationID != id {
				t.Fatalf("Poll after drain canceled = %+v, %v; want completed result", result, err)
			}
			if h.cordon.run(runID) != nil {
				t.Fatal("finished review run directory was not released after drain canceled")
			}
			if got := h.cordon.launchCount(runID); got != 1 {
				t.Fatalf("launch count = %d, want 1", got)
			}
		})

		t.Run(vendorName+"/rollback collects without replay", func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			h := newHarness(t).(*cordonedReviewHarness)
			id := domain.InvocationID("review-drain-rollback-" + vendorName)
			req := h.Prepare(t, id, contract.Scenario{Outcome: contract.OutcomeComplete})
			if err := h.source.RequestReview(ctx, id, req); err != nil {
				t.Fatal(err)
			}
			h.AwaitReady(t, id)
			runID := cordonedReviewRunID(id)
			recordDrain(t, h.st, domain.UpdateDrainDraining, cordonedReviewTestNow)

			checkpointPath := filepath.Join(t.TempDir(), "checkpoint.db")
			if err := store.CopyDatabaseFile(ctx, h.dbPath, checkpointPath); err != nil {
				t.Fatalf("CopyDatabaseFile: %v", err)
			}

			h.endCleanWithoutWaitingReady(t, id)
			waitFor(t, "outcome persisted between checkpoint and daemon unregister", func() bool {
				_, ready, err := h.journal.GetCodexReviewOutcome(ctx, string(id))
				return err == nil && !ready && !h.source.isRunning(id)
			})
			if h.cordon.run(runID) == nil {
				t.Fatal("finished review run directory was released while an update drain was in force")
			}

			h.view.detach()
			h.kill()
			restored := storetest.Open(t, checkpointPath, store.Options{})
			recordDrain(t, restored, domain.UpdateDrainLifted, cordonedReviewTestNow.Add(2*time.Second))
			h.st = restored
			h.journal = reviewstore.New(restored)
			if _, _, err := h.journal.GetCodexReviewOutcome(ctx, string(id)); !errors.Is(err, reviewjournal.ErrCodexReviewOutcomeNotFound) {
				t.Fatalf("restored checkpoint unexpectedly has an outcome: %v", err)
			}
			restarted := h.Restart(t)
			status, err := restarted.Inspect(ctx, id)
			if err != nil || status != exec.StatusRunning {
				t.Fatalf("Inspect on rolled-back store = %s, %v; want running recovery", status, err)
			}
			h.awaitOutcome(t, id)
			result, err := restarted.Poll(ctx, id)
			if err != nil || result.InvocationID != id {
				t.Fatalf("Poll after rollback recovery = %+v, %v; want completed result", result, err)
			}
			if got := h.cordon.launchCount(runID); got != 1 {
				t.Fatalf("launch count across rollback = %d, want 1", got)
			}
			if h.cordon.run(runID) != nil {
				t.Fatal("recovered review run directory was not released after collection")
			}
		})
	}
}

func TestCordonedReviewCanceledDuringDrainReleasesAndMarksReady(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newCordonedAntigravityReviewHarness(t).(*cordonedReviewHarness)
	id := domain.InvocationID("review-cancel-drain")
	req := h.Prepare(t, id, contract.Scenario{Outcome: contract.OutcomeComplete})
	if err := h.source.RequestReview(ctx, id, req); err != nil {
		t.Fatal(err)
	}
	h.AwaitReady(t, id)
	runID := cordonedReviewRunID(id)
	if err := h.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordUpdateDrainTransition(ctx, domain.UpdateDrainTransition{
			State:      domain.UpdateDrainDraining,
			Build:      domain.Digest(contentaddr.Sum([]byte("build-a"))),
			OccurredAt: cordonedReviewTestNow,
		})
	}); err != nil {
		t.Fatal(err)
	}

	if err := h.source.CancelReview(ctx, id); err != nil {
		t.Fatalf("CancelReview during drain: %v", err)
	}
	h.awaitOutcome(t, id)
	if h.cordon.run(runID) != nil {
		t.Fatal("canceled review run directory stayed on disk during drain")
	}
	if err := h.signInAgain(t); err != nil {
		t.Fatalf("canceled Antigravity review kept its home hold during drain: %v", err)
	}
}

func TestCordonedReviewFinishedUnderDrainDiscardedWhenNewBuildChangesDigest(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newCordonedReviewHarness(t).(*cordonedReviewHarness)
	id := domain.InvocationID("review-drain-new-digest")
	req := h.Prepare(t, id, contract.Scenario{Outcome: contract.OutcomeComplete})
	if err := h.source.RequestReview(ctx, id, req); err != nil {
		t.Fatal(err)
	}
	h.AwaitReady(t, id)
	if err := h.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordUpdateDrainTransition(ctx, domain.UpdateDrainTransition{
			State:      domain.UpdateDrainDraining,
			Build:      domain.Digest(contentaddr.Sum([]byte("build-a"))),
			OccurredAt: cordonedReviewTestNow,
		})
	}); err != nil {
		t.Fatal(err)
	}

	h.endCleanWithoutWaitingReady(t, id)
	waitFor(t, "unready outcome persisted while draining", func() bool {
		_, ready, err := h.journal.GetCodexReviewOutcome(ctx, string(id))
		return err == nil && !ready && !h.source.isRunning(id)
	})

	if err := h.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordUpdateDrainTransition(ctx, domain.UpdateDrainTransition{
			State:      domain.UpdateDrainLifted,
			Build:      domain.Digest(contentaddr.Sum([]byte("build-b"))),
			OccurredAt: cordonedReviewTestNow.Add(time.Second),
		})
	}); err != nil {
		t.Fatal(err)
	}
	next := h.Restart(t).(*cordonedReviewSource)
	next.cfg.configurationDigest = domain.Digest(contentaddr.Sum([]byte("new build review configuration")))

	status, err := next.Inspect(ctx, id)
	if err != nil || status != exec.StatusFailed {
		t.Fatalf("Inspect on new build with changed digest = %s, %v; want failed", status, err)
	}
	result, err := next.Poll(ctx, id)
	if got := exec.ClassifyReviewSourceFailure(err); !errors.Is(err, exec.ErrNoResult) || got != domain.ReviewFailureTransient {
		t.Fatalf("Poll on new build with changed digest = %+v, %v (%s); want transient ErrNoResult", result, err, got)
	}
	if h.cordon.run(cordonedReviewRunID(id)) != nil {
		t.Fatal("discarded review run directory was not released after new build inspected it")
	}
}

func TestShutdownReturnsWithoutWaitingForKeptReviewOrInterruptedCheck(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		h := newCordonedReviewHarness(t).(*cordonedReviewHarness)
		id := domain.InvocationID("review-shutdown-kept")
		req := h.Prepare(t, id, contract.Scenario{Outcome: contract.OutcomeComplete})
		if err := h.source.RequestReview(ctx, id, req); err != nil {
			t.Fatal(err)
		}
		h.AwaitReady(t, id)
		runID := cordonedReviewRunID(id)

		running := engine.NewRunningWork()
		checkCtx, endCheck := running.BeginInterruptible(ctx, domain.RestartBlockerVerificationJob, engine.OperationWork("slow-check"))
		defer endCheck()
		checkDetached := make(chan struct{})
		checkExited := make(chan struct{})
		go func() {
			defer close(checkExited)
			<-checkCtx.Done()
			select {
			case <-time.After(120 * time.Second):
			case <-checkDetached:
			}
		}()

		drainStart := time.Now()
		running.Interrupt()
		if elapsed := time.Since(drainStart); elapsed >= 5*time.Second {
			t.Fatalf("readiness took %v, want < 5s", elapsed)
		}
		if got := running.Counts(); len(got) != 0 {
			t.Fatalf("running counts after drain interrupt = %v, want empty", got)
		}

		shutdownStart := time.Now()
		h.view.detach()
		close(checkDetached)
		synctest.Wait()
		<-checkExited
		if h.source.isRunning(id) {
			t.Fatal("kept review goroutine did not exit immediately on backend detach")
		}
		if elapsed := time.Since(shutdownStart); elapsed >= 60*time.Second {
			t.Fatalf("shutdown took %v, want < 60s", elapsed)
		}
		if _, _, err := h.journal.GetCodexReviewOutcome(ctx, string(id)); !errors.Is(err, reviewjournal.ErrCodexReviewOutcomeNotFound) {
			t.Fatalf("shutdown wrote an outcome for the kept review: %v", err)
		}
		select {
		case <-h.cordon.run(runID).ended:
			t.Fatal("shutdown canceled the kept review")
		default:
		}
	})
}
