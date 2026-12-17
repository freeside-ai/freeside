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

	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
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
