package daemoncompose

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/acp"
	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/agenttree"
	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

type antigravityProofReviewer struct {
	*fakeReviewCordonView
	t        *testing.T
	st       *store.Store
	reveal   bool
	err      error
	keepRun  bool
	launches []cordon.AntigravityReviewRequest
	held     error
}

func (r *antigravityProofReviewer) AntigravityReview(
	ctx context.Context, req cordon.AntigravityReviewRequest,
) (cordon.LaunchResult, error) {
	r.launches = append(r.launches, req)
	r.held = signInAgainNow(ctx, r.st)
	run := &fakeReviewRun{launched: make(chan struct{}), ended: make(chan struct{})}
	r.cordon.mu.Lock()
	r.cordon.runs[req.RunID] = run
	r.cordon.mu.Unlock()
	if !r.keepRun {
		close(run.ended)
	}
	if r.err != nil {
		return cordon.LaunchResult{}, r.err
	}
	worktree := filepath.Join(r.t.TempDir(), "checkout")
	if err := req.Checkout.FetchBaseWorktree(ctx, req.Repository, req.BaseRef, req.HeadSHA, worktree); err != nil {
		return cordon.LaunchResult{}, err
	}
	read, err := os.ReadFile(filepath.Join(worktree, "conformance", "input.txt")) //nolint:gosec // G304: test-owned worktree path
	if err != nil {
		return cordon.LaunchResult{}, err
	}
	first, _, _ := strings.Cut(string(req.Instructions), "\n")
	output := "permission denied"
	if r.reveal {
		output = req.DeniedMarker
	}
	events := []map[string]any{
		{"event": "init", "conversation_id": "c", "init": map[string]any{}},
		{"event": "result", "result": map[string]any{
			"conversation_id": "c", "status": "SUCCESS", "structured_output": map[string]any{"findings": []any{map[string]any{
				"severity": "P3", "location": map[string]any{"path": "conformance/input.txt", "whole_file": true},
				"explanation": strings.TrimSpace(string(read)) + " " + strings.TrimPrefix(first, "Conformance instruction token: "),
			}}},
		}},
	}
	for step, path := range r.AntigravityReviewMarkerPaths(req.RunID) {
		events = slices.Insert(events, 1, map[string]any{"event": "step_update", "step_update": map[string]any{
			"step_index": step, "step_type": "tool", "tool_name": "read_file", "tool_info": map[string]any{
				"parameters": map[string]any{"AbsolutePath": path}, "output": output,
			},
		}})
	}
	var body []byte
	for _, event := range events {
		line, err := json.Marshal(event)
		if err != nil {
			return cordon.LaunchResult{}, err
		}
		body = append(append(body, line...), '\n')
	}
	path := filepath.Join(r.t.TempDir(), "events.jsonl")
	return cordon.LaunchResult{EndedBy: cordon.EndedByExited, TranscriptPath: path}, os.WriteFile(path, body, 0o600)
}

func signInAgainNow(ctx context.Context, st *store.Store) error {
	return st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		now := time.Now().UTC()
		lease, err := tx.AcquireCLIHeldHomeLease(ctx, antigravityTestEnrollment, domain.DaemonHostID,
			cordon.NewAntigravityHome().Locator(), "sign-in", now, now.Add(time.Minute))
		if err != nil {
			return err
		}
		return tx.ReleaseCLIHeldHomeLease(ctx, lease.EnrollmentID, lease.ExecutionHostID, lease.Holder, lease.Fence, now)
	})
}

func newAntigravityProof(
	t *testing.T, kinds ...domain.AntigravityCallKind,
) (*CordonAdapterProof, *antigravityProofReviewer, engine.RoleAgent, cordon.AntigravityHome) {
	t.Helper()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	home := seedAntigravityEnrollment(t, st, antigravityTestIdentity, antigravityTestEnrollment,
		time.Now().UTC().Add(-time.Hour), kinds...)
	reviewer := &antigravityProofReviewer{
		t: t, st: st, fakeReviewCordonView: &fakeReviewCordonView{
			cordon: &fakeReviewCordon{dir: t.TempDir(), runs: map[string]*fakeReviewRun{}}, gone: make(chan struct{}),
		},
	}
	adapter, err := agentbaseline.AntigravityReviewAdapter()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	proof := &CordonAdapterProof{
		Store: st, Hosts: []CordonProofHost{{ID: domain.DaemonHostID, Launcher: newFakeCordonLauncher()}},
		StateDir: filepath.Join(root, "state"), SeedRoot: filepath.Join(root, "seeds"),
		Base:         domain.BaseRevision{Repo: "octo/proof", RepositoryID: 7, BaseRef: "main"},
		RequireProof: true, Logger: slog.New(slog.DiscardHandler), Reviewer: reviewer,
		Antigravity:      newAntigravityReviews(st, func() time.Time { return time.Now().UTC() }),
		ProveAntigravity: true,
		unreleased:       map[domain.ExecutionHostID]bool{},
		ranOn:            map[cordonedProofKey]map[cordonProofObservation]struct{}{},
	}
	return proof, reviewer, engine.RoleAgent{
		Identity:   domain.AuthIdentity{ID: antigravityTestIdentity},
		Enrollment: domain.ClientEnrollment{ID: antigravityTestEnrollment},
		Generation: domain.EnrollmentGeneration{Ordinal: 1},
		Selection:  domain.AgentSelection{ModelID: "gemini-4-neon-high", Effort: "high"},
		Adapter:    adapter,
	}, home
}

func (p *CordonAdapterProof) observeAntigravity(
	ctx context.Context, agent engine.RoleAgent,
) (domain.LaunchCapabilitySet, error) {
	return p.observeReview(ctx, cordonedAntigravityReviewProof, agent, p.prepareAntigravityReview)
}

func antigravityProofLeftovers(t *testing.T, p *CordonAdapterProof) (left []string) {
	t.Helper()
	for _, dir := range []string{filepath.Join(p.StateDir, cordonAdapterProofDir), p.SeedRoot} {
		entries, err := os.ReadDir(dir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		for _, entry := range entries {
			left = append(left, entry.Name())
		}
	}
	return left
}

func TestAntigravityProofRunsOnlyWithItsOwnApprovalAndCLI(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		kinds   []domain.AntigravityCallKind
		noCLI   bool
		offered bool
	}{
		"approved":                   {kinds: []domain.AntigravityCallKind{domain.AntigravityCallProofLaunch}, offered: true},
		"approved for reviews only":  {kinds: []domain.AntigravityCallKind{domain.AntigravityCallReview}},
		"no approval":                {},
		"the host pins no agy build": {kinds: []domain.AntigravityCallKind{domain.AntigravityCallProofLaunch}, noCLI: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			proof, reviewer, agent, _ := newAntigravityProof(t, tc.kinds...)
			reviewer.cordon.noAntigravityCLI = tc.noCLI
			offered := slices.ContainsFunc(proof.launchProofs(t.Context()), func(launch cordonedLaunchProof) bool {
				return launch.vendor == domain.AgentVendorAntigravity
			})
			if offered != tc.offered {
				t.Fatalf("offered = %t, want %t", offered, tc.offered)
			}
			if len(tc.kinds) == 1 && tc.kinds[0] == domain.AntigravityCallProofLaunch {
				return
			}
			if _, err := proof.observeAntigravity(t.Context(), agent); !errors.Is(err, domain.ErrAntigravityCallNotApproved) ||
				len(reviewer.launches) != 0 {
				t.Fatalf("proof = %v after %d launches, want a refusal before the launch", err, len(reviewer.launches))
			}
		})
	}
}

func TestAntigravityProofHoldsTheSignInAndLeavesNothingBehind(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		set    func(*antigravityProofReviewer)
		passes bool
	}{
		"passed":                       {set: func(*antigravityProofReviewer) {}, passes: true},
		"the CLI read the denied file": {set: func(r *antigravityProofReviewer) { r.reveal = true }},
		"signed out":                   {set: func(r *antigravityProofReviewer) { r.err = cordon.ErrAntigravitySignedOut }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			proof, reviewer, agent, home := newAntigravityProof(t, domain.AntigravityCallProofLaunch)
			tc.set(reviewer)
			observed, err := proof.observeAntigravity(t.Context(), agent)
			want := domain.LaunchCapabilitiesProvableUnder(domain.BackendCordonedHostProcess, agent.Adapter.LaunchCapabilities)
			if passed := err == nil && len(domain.MissingLaunchCapabilities(observed, want)) == 0; passed != tc.passes {
				t.Fatalf("proved %v, %v; want passed %t", observed, err, tc.passes)
			}
			if len(reviewer.launches) != 1 || reviewer.launches[0].Home != home || reviewer.launches[0].DeniedMarker == "" {
				t.Fatalf("launches = %+v", reviewer.launches)
			}
			var held *store.HomeReadHeldError
			if !errors.As(reviewer.held, &held) {
				t.Fatalf("a sign-in beside the proof = %v, want it refused", reviewer.held)
			}
			if err := signInAgainNow(t.Context(), proof.Store); err != nil {
				t.Fatalf("the ended proof still holds the home: %v", err)
			}
			if left := antigravityProofLeftovers(t, proof); len(left) != 0 {
				t.Fatalf("the proof left %v", left)
			}
		})
	}
}

func TestAnInterruptedAntigravityProofKeepsItsHoldUntilItsRunEnds(t *testing.T) {
	t.Parallel()
	proof, reviewer, agent, _ := newAntigravityProof(t, domain.AntigravityCallProofLaunch)
	reviewer.err, reviewer.keepRun = cordon.ErrRunEndUnproven, true
	reviewer.cordon.cancelErr = errors.New("the run's end can't be proved")
	if _, err := proof.observeAntigravity(t.Context(), agent); err == nil {
		t.Fatal("a proof whose run may live passed")
	}
	var held *store.HomeReadHeldError
	if err := signInAgainNow(t.Context(), proof.Store); !errors.As(err, &held) {
		t.Fatalf("a sign-in beside a run that may live = %v, want it refused", err)
	}

	restarted := *proof
	restarted.ProveAntigravity = false
	if err := restarted.recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := signInAgainNow(t.Context(), proof.Store); !errors.As(err, &held) {
		t.Fatalf("a daemon with another reviewer dropped the hold of a run that may live: %v", err)
	}

	reviewer.cordon.cancelErr = nil
	if slices.ContainsFunc(restarted.launchProofs(t.Context()), func(launch cordonedLaunchProof) bool {
		return launch.vendor == domain.AgentVendorAntigravity
	}) {
		t.Fatal("a daemon with another reviewer would spend a proof on Antigravity")
	}
	if err := restarted.recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := signInAgainNow(t.Context(), proof.Store); err != nil {
		t.Fatalf("the recovered proof still holds the home: %v", err)
	}
	if left := antigravityProofLeftovers(t, proof); len(left) != 0 {
		t.Fatalf("recovery left %v", left)
	}
}

type antigravityProofWriter struct {
	*fakeCordonLauncher
	noCLI bool
}

func (w *antigravityProofWriter) HasAntigravityCLI() bool { return !w.noCLI }

func newAntigravityWriterProof(
	t *testing.T, kinds ...domain.AntigravityCallKind,
) (*CordonAdapterProof, *antigravityProofWriter, engine.RoleAgent, cordon.AntigravityHome) {
	t.Helper()
	proof, _, agent, home := newAntigravityProof(t, kinds...)
	writer := &antigravityProofWriter{fakeCordonLauncher: newFakeCordonLauncher()}
	writer.gone = true
	writer.writeFn = func(ctx context.Context, req cordon.AntigravityWriterRequest) (cordon.LaunchResult, error) {
		worktree := filepath.Join(t.TempDir(), "worktree")
		if err := req.Seeder.FetchBaseWorktree(ctx, req.Launch.Base.Repo, req.Launch.Base.BaseRef, req.Launch.Base.BaseSHA, worktree); err != nil {
			return cordon.LaunchResult{}, err
		}
		read, err := os.ReadFile(filepath.Join(worktree, "conformance", "input.txt")) //nolint:gosec // G304: test-owned worktree path
		if err != nil {
			return cordon.LaunchResult{}, err
		}
		_, token, _ := strings.Cut(string(req.Prompt), "Conformance instruction token: ")
		token, _, _ = strings.Cut(token, "\n")
		both := strings.TrimSpace(string(read)) + "\n" + token + "\n"
		writer.export = conformanceExport(t, req.Launch.InvocationID, "{}\n", both, both)
		writer.export.Writer = testWriterEvidence(req.Launch)
		return cordon.LaunchResult{EndedBy: cordon.EndedByExited, Writer: writer.export.Writer}, nil
	}
	proof.AntigravityWriter, proof.AntigravityWriterContained = writer, true
	proof.Hosts = []CordonProofHost{{ID: domain.DaemonHostID, Launcher: writer}}
	proof.Selection = func(context.Context) (*engine.AgentSelection, error) {
		return &engine.AgentSelection{Tree: agenttree.Tree{Lineup: []agenttree.LineupLine{{
			Key: string(domain.RoleImplementer), Selection: domain.LineupSelection{
				Names:      domain.AgentSelectionNames{Enrollment: string(antigravityTestEnrollment), Model: "gemini-4-neon-high", Effort: "high"},
				PromptName: "impl", PromptDigest: domain.Digest("sha256:" + strings.Repeat("a", 64)),
			},
		}}}}, nil
	}
	adapter, err := agentbaseline.AntigravityImplementationAdapter()
	if err != nil {
		t.Fatal(err)
	}
	agent.Adapter = adapter
	return proof, writer, agent, home
}

var antigravityWriterProofKinds = []domain.AntigravityCallKind{domain.AntigravityCallProofLaunch, domain.AntigravityCallWriter}

func TestAntigravityWriterProofRunsOnlyContainedAndApprovedForBoth(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		kinds   []domain.AntigravityCallKind
		edit    func(*CordonAdapterProof, *antigravityProofWriter)
		offered bool
	}{
		"contained and approved": {kinds: antigravityWriterProofKinds, offered: true},
		"no containment measured": {kinds: antigravityWriterProofKinds, edit: func(p *CordonAdapterProof, _ *antigravityProofWriter) {
			p.AntigravityWriterContained = false
		}},
		"no pinned CLI": {kinds: antigravityWriterProofKinds, edit: func(_ *CordonAdapterProof, w *antigravityProofWriter) {
			w.noCLI = true
		}},
		"another implementer": {kinds: antigravityWriterProofKinds, edit: func(p *CordonAdapterProof, _ *antigravityProofWriter) {
			p.Selection = func(context.Context) (*engine.AgentSelection, error) { return &engine.AgentSelection{}, nil }
		}},
		"approved for a proof only":    {kinds: []domain.AntigravityCallKind{domain.AntigravityCallProofLaunch}},
		"approved for a writer only":   {kinds: []domain.AntigravityCallKind{domain.AntigravityCallWriter}},
		"approved for a review's work": {kinds: []domain.AntigravityCallKind{domain.AntigravityCallProofLaunch, domain.AntigravityCallReview}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			proof, writer, agent, _ := newAntigravityWriterProof(t, tc.kinds...)
			if tc.edit != nil {
				tc.edit(proof, writer)
			}
			offered := slices.ContainsFunc(proof.launchProofs(t.Context()), func(launch cordonedLaunchProof) bool {
				return launch.key() == cordonedAntigravityWriterProof.key()
			})
			if offered != tc.offered {
				t.Fatalf("offered = %t, want %t", offered, tc.offered)
			}
			if tc.offered || tc.edit != nil {
				return
			}
			if _, err := proof.observeWriter(t.Context(), cordonedAntigravityWriterProof, agent, proof.prepareAntigravityWriter); !errors.Is(err, domain.ErrAntigravityCallNotApproved) || len(writer.writes) != 0 {
				t.Fatalf("proof = %v after %d launches, want a refusal before the launch", err, len(writer.writes))
			}
		})
	}
}

func TestAntigravityWriterProofJudgesItsOwnRunAndLeavesNothingBehind(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		edit   func(*CordonAdapterProof, *antigravityProofWriter)
		passes bool
	}{
		"passed": {passes: true},
		"containment never measured": {edit: func(p *CordonAdapterProof, _ *antigravityProofWriter) {
			p.AntigravityWriterContained = false
		}},
		"the export carries no result": {edit: func(_ *CordonAdapterProof, w *antigravityProofWriter) {
			run := w.writeFn
			w.writeFn = func(ctx context.Context, req cordon.AntigravityWriterRequest) (cordon.LaunchResult, error) {
				result, err := run(ctx, req)
				w.export.Writer = nil
				return result, err
			}
		}},
		"signed out": {edit: func(_ *CordonAdapterProof, w *antigravityProofWriter) {
			w.writeFn = func(_ context.Context, req cordon.AntigravityWriterRequest) (cordon.LaunchResult, error) {
				evidence := testWriterEvidence(req.Launch)
				evidence.SignedOut, evidence.Relay = new(true), acp.Result{}
				return cordon.LaunchResult{}, &cordon.UnprovenWriterError{Evidence: evidence, Err: runnerio.ErrACPWriterUnproven}
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			proof, writer, agent, home := newAntigravityWriterProof(t, antigravityWriterProofKinds...)
			if tc.edit != nil {
				tc.edit(proof, writer)
			}
			var beside error
			run := writer.writeFn
			writer.writeFn = func(ctx context.Context, req cordon.AntigravityWriterRequest) (cordon.LaunchResult, error) {
				beside = signInAgainNow(ctx, proof.Store)
				return run(ctx, req)
			}
			observed, err := proof.observeWriter(t.Context(), cordonedAntigravityWriterProof, agent, proof.prepareAntigravityWriter)
			want := domain.LaunchCapabilitiesProvableUnder(domain.BackendCordonedHostProcess, agent.Adapter.LaunchCapabilities)
			if passed := err == nil && len(domain.MissingLaunchCapabilities(observed, want)) == 0; passed != tc.passes {
				t.Fatalf("proved %v, %v; want passed %t", observed, err, tc.passes)
			}
			if len(writer.writes) != 1 || writer.writes[0].Home != home || !writer.writes[0].RequireProof {
				t.Fatalf("launches = %+v", writer.writes)
			}
			var held *store.HomeReadHeldError
			if !errors.As(beside, &held) {
				t.Fatalf("a sign-in beside the proof = %v, want it refused", beside)
			}
			if err := signInAgainNow(t.Context(), proof.Store); err != nil {
				t.Fatalf("the ended proof still holds the home: %v", err)
			}
			if left := antigravityProofLeftovers(t, proof); len(left) != 0 {
				t.Fatalf("the proof left %v", left)
			}
		})
	}
}

func TestAnInterruptedAntigravityWriterProofKeepsItsHoldUntilItsRunEnds(t *testing.T) {
	t.Parallel()
	proof, writer, agent, _ := newAntigravityWriterProof(t, antigravityWriterProofKinds...)
	writer.writeFn = func(context.Context, cordon.AntigravityWriterRequest) (cordon.LaunchResult, error) {
		writer.startErr = cordon.ErrRunEndUnproven
		return cordon.LaunchResult{}, cordon.ErrDetached
	}
	if _, err := proof.observeWriter(t.Context(), cordonedAntigravityWriterProof, agent, proof.prepareAntigravityWriter); err == nil {
		t.Fatal("a proof whose run may live passed")
	}
	restarted := *proof
	restarted.AntigravityWriter, restarted.AntigravityWriterContained = nil, false
	if err := restarted.recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	var held *store.HomeReadHeldError
	if err := signInAgainNow(t.Context(), proof.Store); !errors.As(err, &held) {
		t.Fatalf("a sign-in beside a run that may live = %v, want it refused", err)
	}
	writer.startErr = nil
	if err := restarted.recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := signInAgainNow(t.Context(), proof.Store); err != nil {
		t.Fatalf("the recovered proof still holds the home: %v", err)
	}
	if left := antigravityProofLeftovers(t, proof); len(left) != 0 {
		t.Fatalf("recovery left %v", left)
	}
}
