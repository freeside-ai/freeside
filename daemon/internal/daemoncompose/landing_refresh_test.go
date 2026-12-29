package daemoncompose

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
	"github.com/freeside-ai/freeside/daemon/internal/landreadiness"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

type landingReadToken struct{}

func (landingReadToken) Token(context.Context, string) (publish.InstallationToken, error) {
	return publish.InstallationToken{Token: "fixture", RepositoryID: 42, Repo: selectorRepo}, nil
}

func landingTransport(t *testing.T, dir string) *engine.GitPublicationTransport {
	t.Helper()
	wrapper := filepath.Join(dir, "git")
	execfixture.Write(t, wrapper, []byte(fmt.Sprintf("#!/bin/sh\nexec git -c protocol.file.allow=always -c 'url.file://%s/.insteadOf=https://example.invalid/' \"$@\"\n", dir)), 0o700)
	tr, err := publish.NewTransport(landingReadToken{}, publish.TransportOptions{RemoteBase: "https://example.invalid", GitPath: wrapper, CredentialDir: filepath.Join(dir, "credentials")})
	landingOK(t, err)
	transport, err := engine.NewGitPublicationTransport(tr)
	landingOK(t, err)
	return transport
}

func landingGit(t *testing.T) (*engine.GitPublicationTransport, string, string, string, string) {
	t.Helper()
	work, _ := newRecipeRepo(t)
	dir := t.TempDir()
	git := func(args ...string) string { return runTestGit(t, work, args...) }
	remote := filepath.Join(dir, selectorRepo+".git")
	git("init", "--bare", remote)
	landingOK(t, os.Mkdir(filepath.Join(work, "src"), 0o700))
	write := func(path, data string) {
		landingOK(t, os.WriteFile(filepath.Join(work, "src", path), []byte(data), 0o600))
	}
	commit := func(message string) string {
		git("add", "-A")
		git("commit", "-qm", message)
		return git("rev-parse", "HEAD")
	}
	write("api.go", "package api\nfunc Old(n int) int {return n}\n")
	write("use.go", "package api\nvar result = Old(1)\n")
	write("fixture.txt", "Old(1)\n")
	fork := commit("Original API")
	git("checkout", "-b", "change")
	write("use.go", "package api\nvar result = Old(2)\n")
	write("fixture.txt", "Old(2)\n")
	commit("Use two")
	write("extra.txt", "extra\n")
	head := commit("Add independent fixture")
	git("checkout", "main")
	write("api.go", "package api\nfunc Current(n int) int {return n}\n")
	write("use.go", "package api\nvar result = Current(1)\n")
	write("fixture.txt", "Current(1)\n")
	tip := commit("Rename Old to Current")
	git("push", remote, "main", "change", "change:refs/pull/11/head")
	transport := landingTransport(t, dir)
	return transport, remote, fork, tip, head
}

func closedLandingReader(t *testing.T, push domain.AutomationEvent) *publish.AutomationReader {
	t.Helper()
	server := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const repo = `{"id":42,"full_name":"owner/repo","owner":{"id":7}}`
		at := push.At.Format(time.RFC3339Nano)
		switch r.URL.Path {
		case "/repos/owner/repo/pulls/11":
			_, _ = fmt.Fprintf(w, `{"number":11,"node_id":"PR","state":"closed","draft":false,"merged":false,"closed_at":"%s","updated_at":"%s","labels":[],"head":{"sha":"%s","ref":"change","repo":%s},"base":{"ref":"main","repo":%s}}`, at, at, push.Push.After, repo, repo)
		case "/graphql":
			_, _ = fmt.Fprintf(w, `{"data":{"repository":{"databaseId":42,"pullRequest":{"id":"PR","headRefOid":"%s","baseRefName":"main","headRefName":"change","state":"CLOSED","updatedAt":"%s","timelineItems":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"__typename":"HeadRefForcePushedEvent","id":"%s","createdAt":"%s","actor":{"databaseId":%d},"pullRequest":{"id":"PR"},"beforeCommit":{"oid":"%s"},"afterCommit":{"oid":"%s"}}]}}}}}`, push.Push.After, at, push.ID, at, push.Push.ActorID, push.Push.Before, push.Push.After)
		default:
			t.Error(r.URL.Path)
		}
	})))
	t.Cleanup(server.Close)
	return publish.NewAutomationReader(handBackReadToken{}, server.Client(), server.URL)
}

func TestLandingRefresh(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	tr, remote, fork, tip, head := landingGit(t)
	fetch := func(base, head string) publish.LandingReplay {
		co, err := tr.FetchBase(ctx, selectorRepo, "main", base, filepath.Join(t.TempDir(), "checkout"))
		landingOK(t, err)
		result, err := tr.ReplayLanding(ctx, co, 42, 11, head)
		landingOK(t, err)
		if len(result.Commits) != 2 || (result.Head == head) != (result.Fork == base) || len(result.RangeDiff) == 0 {
			t.Fatal(result)
		}
		first := result.Commits[0].Head
		git := func(args ...string) string { return runTestGit(t, co.Dir(), args...) }
		if git("rev-parse", first+"^") != base || git("rev-parse", result.Head+"^") != first || git("show", first+":src/fixture.txt") != "Current(2)" || git("show", first+":src/use.go") != "package api\nvar result = Current(2)" || git("show", result.Head+":src/extra.txt") != "extra" {
			t.Fatal("wrong replay")
		}
		return result
	}
	replay := fetch(tip, head)
	if replay.Fork != fork || len(replay.Commits[0].Conflicts) != 2 {
		t.Fatal(replay)
	}
	f := newDelegation(t)
	a := f.a
	h := f.decision.Designation
	var pin domain.AutomationSnapshot
	g := &f.decision.Grants[0]
	g.Action = domain.UpdatePRRef
	grant := prepareLandingEnrollment(t, f)
	f.decision.Probe.Permissions["contents"] = "write"
	f.decision.Probe.Lease = true
	f.publish()
	f.run("setup")
	f.run("resume")
	progress := domain.AutomationProgress{Scope: h.Scope, Cutoff: f.handover.Cutoff.Unix(), Revision: 1, Through: f.now.Unix()}
	e := domain.AutomationEvent{Scope: h.Scope, PR: 11, ID: "approval", Position: progress.Through, At: f.now, Kind: domain.ApprovalObserved, Approval: &domain.AutomationLabelEvent{ActorID: 12, Head: head}}
	landingOK(t, a.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.RecordDefaultBranchRecipe(ctx, domain.DefaultBranchRecipe{RepositoryID: 42, Branch: "main", CommitSHA: tip, ObservedAt: f.now, RecipeDigest: verify.RecipeDigest([]byte(testRecipe))}); err != nil {
			return err
		}
		return tx.ObserveAutomation(ctx, e, &progress)
	}))
	pull := publish.AutomationPull{Number: 11, Open: true, Approved: true, HeadRepositoryID: 42, HeadSHA: head, HeadRef: "refs/heads/change", BaseRef: "refs/heads/main"}
	witnessed := engine.LandingGrant{Event: e, Head: head, HeadRef: pull.HeadRef, BaseRef: pull.BaseRef, Proposed: replay.Before, RefVersion: 1, Permission: "write", Attribution: "individual", Witness: delegationID(t, "proof")}
	record := witnessedApproval{Holder: h, At: e.At, Grant: witnessed}
	approval := delegationID(t, record)
	msg, err := json.Marshal(record)
	landingOK(t, err)
	f.put("evidence/"+contentaddr.Hex(string(approval)), approvalSignatures{ed25519.Sign(f.admin, msg), ed25519.Sign(f.machine, msg)})
	f.put("evidence/"+contentaddr.Hex(string(g.Bounds.Policy)), `"policy"`)
	scope := []string{"src/**"}
	occ := domain.AutomationOccurrence{Event: e, Landing: &domain.LandingArtifact{HeadRef: pull.HeadRef, BaseRef: pull.BaseRef, Proof: approval, Permission: "write", DeclaredScope: scope}}
	id, err := a.Begin(ctx, occ)
	landingOK(t, err)
	var profile domain.AutomationTrustProfile
	landingOK(t, a.st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		profile, err = tx.LatestTrustProfile(ctx, selectorRepo)
		if err != nil {
			return err
		}
		occ, err = tx.AutomationOccurrence(ctx, id)
		if err != nil {
			return err
		}
		pin, err = tx.AutomationSnapshot(ctx, occ.Snapshot)
		return err
	}))
	reader := &selectionReader{}
	watch := publish.AutomationWatch{Repo: selectorRepo, Scope: h.Scope, OwnerID: h.OwnerID}
	var checks, reviews int
	var observation publish.PullReviewObservation
	runtime := &landingRuntime{git: tr, configuration: profile.Review.ConfigDigest, recipes: map[domain.Digest]bool{verify.RecipeDigest([]byte(testRecipe)): true}, artifacts: reviewInstructionBlobs{}, check: func(ctx context.Context, c engine.HostCheck) (int, error) {
		tree, remove, err := c.Tree(ctx)
		if err != nil {
			return 0, err
		}
		defer func() { landingOK(t, remove()) }()
		root, err := os.OpenRoot(tree)
		landingOK(t, err)
		defer func() { landingOK(t, root.Close()) }()
		data, err := root.ReadFile("src/fixture.txt")
		if err != nil || string(data) != "Current(2)\n" {
			t.Fatal("wrong check tree", err)
		}
		checks++
		c.Ended(engine.HostCheckCommand{Position: 1, Argv: c.Commands[0].Argv, Outcome: engine.HostCheckExited})
		return 0, nil
	}, review: func(ctx context.Context, id domain.Digest, read engine.ReadJudgmentFacts, _ engine.PublicationCheckout) (exec.ReviewResult, error) {
		facts, err := read(ctx)
		landingOK(t, err)
		if facts.Head != pull.HeadSHA || facts.Review.HeadSHA != replay.Head || len(facts.Review.Verification.ArtifactDigests) != 2 {
			t.Fatal(facts)
		}
		reviews++
		d := delegationID(t, facts)
		admission, err := domain.NewReviewAdmission(domain.ReviewAdmission{InvocationID: "review", Role: domain.RoleReviewer, AuthIdentityID: "reviewer", RunnerClass: domain.BackendCordonedHostProcess, ExecutionHostID: domain.DaemonHostID, AdmittedAt: f.now, Automation: &domain.OccurrenceReview{Occurrence: id, Facts: d, Deadline: f.now.Add(time.Minute)}, AgentBinding: domain.AdmissionAgentBinding{AgentDigest: d, LaunchDigest: d, TreatmentDigest: d, PricingRevision: "revision", LineupRevision: d, EnrollmentID: "reviewer", EnrollmentGeneration: 1, StoreManifestDigest: &d, EffectiveEgress: []string{"example.invalid:443"}, RouteModelID: "review", RequestedEffort: domain.EffortHigh, NativeEffort: "high", SelectionSource: domain.AgentSelectionSourceLineup}})
		landingOK(t, err)
		return exec.ReviewResult{InvocationID: "review", Admission: admission, ConfigurationDigest: profile.Review.ConfigDigest, InstructionDigest: d, CompletionEvidence: d, BaseSHA: facts.Base, HeadSHA: facts.Review.HeadSHA, Findings: []domain.Finding{}, CompletedAt: f.now}, nil
	}}
	var body string
	r := ActiveResourceReconciler{Store: a.st, Now: a.now, automation: a, landing: runtime, Pull: func(context.Context, string, int) (publish.PullObservation, error) {
		return publish.PullObservation{Number: pull.Number, State: "open", HeadSHA: pull.HeadSHA, HeadRef: "change", BaseRef: "main", BaseRepoID: 42, Body: body}, nil
	}, discoverAutomation: func(context.Context, publish.AutomationWatch) ([]publish.AutomationPull, error) {
		return []publish.AutomationPull{pull}, nil
	}, Review: func(context.Context, string, int) (publish.PullReviewObservation, error) {
		return observation, nil
	}, reviewInvalidate: func(string, int) {}}
	var events []domain.AutomationEvent
	inventory := func() engine.LandingInventory {
		open, err := openPullDigest([]publish.AutomationPull{pull})
		landingOK(t, err)
		return engine.LandingInventory{OpenPulls: open, Holder: h, Target: reader.target, Release: delegationID(t, "release"), Grants: map[string]engine.LandingWitness{e.ID: {Grant: witnessed, HistoryComplete: true, ThroughVersion: int64(len(events) + 1), Pushes: slices.Clone(events), Scope: scope}}}
	}
	reselect := func(p *landingPass) {
		landingOK(t, a.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
			var err error
			progress, err = tx.AutomationProgress(ctx, h.Scope)
			if err != nil {
				return err
			}
			held, err := tx.LandingSelection(ctx, 42)
			if err != nil {
				return err
			}
			p.next.Serial = held.Serial
			return tx.SaveLandingSelection(ctx, progress, p.next)
		}))
	}
	for n := range 3 {
		reader.target = publish.LandingTarget{Branch: "main", Tip: tip, Policy: delegationID(t, "AGENTS")}
		reader.facts.ActorID = 12
		reader.facts.Facts.Head = pull.HeadSHA
		reader.facts.Facts.BaseBranch = "main"
		effect := domain.AutomationEffect{Action: domain.UpdatePRRef, Occurrence: id, Head: pull.HeadSHA, Update: &domain.AutomationRefUpdate{Ref: pull.HeadRef, NewHead: replay.Head}}
		f.decision.Effect = &automationAuthorization{Payload: delegationID(t, effect), Grant: grant, PR: e.PR, Head: effect.Head, Base: pull.BaseRef, Cost: 1, Changes: engine.AutomationChanges{Complete: true, Proposed: witnessed.Proposed, Integrated: replay.Changes}}
		f.decision.Landing = new(inventory())
		f.publish()
		var selected store.LandingSelection
		var control domain.AutomationControl
		landingOK(t, a.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
			var err error
			control, err = tx.CurrentAutomationControl(ctx, h.Scope)
			if err != nil {
				return err
			}
			current, err := tx.LandingSelection(ctx, 42)
			if err != nil {
				return err
			}
			selected = store.LandingSelection{Serial: current.Serial, Occurrence: id, Event: e.ID, PR: e.PR, ApprovedHead: head, Head: pull.HeadSHA, Tip: tip, GrantEvidence: approval, Advice: delegationID(t, "advice")}
			return tx.SaveLandingSelection(ctx, progress, selected)
		}))
		live, err := a.admit(ctx, automationChallenge{Scope: h.Scope, Snapshot: occ.Snapshot, Operation: "landing-select", Revision: control.Revision, Payload: delegationID(t, inventory())})
		landingOK(t, err)
		proof := store.LandingProof{Occurrence: occ, Request: store.ReadinessRequest{Scope: h.Scope, PR: e.PR, Occurrence: id, Admission: store.ReadinessAdmission{Snapshot: occ.Snapshot, Decision: inventory().Release}, Facts: reader.facts.Facts}, Proposed: witnessed.Proposed, GrantEvidence: approval, Advice: selected.Advice, Bounds: g.Bounds, Allowed: scope, Protected: store.LandingExclusions(profile, engine.AutomationControlPaths), Pushes: events}
		p := landingPass{chosen: &proof, pin: pin, latest: pin, watch: watch, pull: pull, reader: reader, inventory: inventory(), next: selected, live: live, facts: reader.facts}
		a.mint = func(ctx context.Context, repo string, h domain.AutomationHolder, action domain.AutomationAction) (publish.InstallationToken, error) {
			tok, err := f.mint(ctx, repo, h, action)
			tok.ExpiresAt = time.Now().Add(time.Minute)
			return tok, err
		}
		if n == 0 {
			l := landingRefresh{ActiveResourceReconciler: &r, landingPass: &p, replay: replay, expected: replay.Before}
			landingOK(t, a.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
				var err error
				l.selected, err = tx.LandingSelection(ctx, 42)
				if err != nil {
					return err
				}
				return l.load(ctx, tx)
			}))
			runtime.configuration = delegationID(t, "different reviewer configuration")
			if err := a.st.WriteInternal(ctx, func(tx *store.InternalTx) error { return l.load(ctx, tx) }); !errors.Is(err, domain.ErrAutomationDenied) {
				t.Fatal("accepted unapproved reviewer configuration", err)
			}
			runtime.configuration = profile.Review.ConfigDigest
			l.evidence, err = l.retain(replay)
			landingOK(t, err)
			l.scrutiny, err = l.advisories(ctx)
			landingOK(t, err)
			fresh, err := l.fresh(ctx)
			landingOK(t, err)
			rollback := errors.New("restore authority")
			for _, change := range []func(*store.InternalTx) error{
				func(tx *store.InternalTx) error {
					paused := control
					paused.Paused = true
					paused.Revision++
					return tx.SetAutomationControl(ctx, paused)
				},
				func(tx *store.InternalTx) error {
					return tx.RevokeAutomation(ctx, landreadiness.Program, delegationID(t, "program"), f.now)
				},
				func(tx *store.InternalTx) error {
					return tx.RevokeAutomation(ctx, domain.Digest(grant), delegationID(t, "withdrawn"), f.now)
				},
			} {
				err := a.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
					if err := change(tx); err != nil {
						return err
					}
					if l.current(ctx, &tx.ReadTx, fresh) == nil {
						t.Fatal("dispatch retained stale authority")
					}
					return rollback
				})
				if !errors.Is(err, rollback) {
					t.Fatal(err)
				}
			}
			started := f.now
			if err := a.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
				again := l
				f.now = started.Add(time.Minute)
				if err := again.load(ctx, tx); err != nil || !again.deadline.Equal(l.deadline) {
					t.Fatal("a reload changed the round deadline", again.deadline, err)
				}
				f.now = l.deadline
				if err := again.load(ctx, tx); !errors.Is(err, engine.ErrJudgmentHeld) {
					t.Fatal("reused an expired round", err)
				}
				for n := range 12 {
					again.selected.Head = fmt.Sprintf("%040x", n+1)
					if err := again.load(ctx, tx); (n < 11) != (err == nil) || (n == 11 && !errors.Is(err, engine.ErrJudgmentHeld)) {
						t.Fatal("wrong round limit", n, err)
					}
				}
				again.selected.Head = l.selected.Head
				if err := again.load(ctx, tx); !errors.Is(err, engine.ErrJudgmentHeld) {
					t.Fatal("the round limit renewed an expired round", err)
				}
				return rollback
			}); !errors.Is(err, rollback) {
				t.Fatal(err)
			}
			f.now = started
			observation.Reviews = []publish.PullReview{{ID: 9, Body: "new finding"}}
			if _, err := l.fresh(ctx); !errors.Is(err, store.ErrStaleWrite) {
				t.Fatal("accepted a stale advisory review", err)
			}
			observation = publish.PullReviewObservation{}
			body = "new advisory"
			if _, err := l.fresh(ctx); !errors.Is(err, store.ErrStaleWrite) {
				t.Fatal("accepted a changed description", err)
			}
			body = ""
			reader.target.Tip = fork
			if _, err := l.fresh(ctx); !errors.Is(err, store.ErrStaleWrite) {
				t.Fatal("accepted a moved tip", err)
			}
			reader.target.Tip = tip
			f.now = f.now.Add(engine.JudgmentWindow)
			if _, err := l.fresh(ctx); err == nil {
				t.Fatal("accepted an expired refresh")
			}
			f.now = f.now.Add(-engine.JudgmentWindow)
			l.checkout, err = tr.FetchBase(ctx, selectorRepo, "main", tip, filepath.Join(t.TempDir(), "checkout"))
			landingOK(t, err)
			good := runtime.check
			calls := 0
			runtime.check = func(_ context.Context, c engine.HostCheck) (int, error) {
				calls++
				c.Ended(engine.HostCheckCommand{Position: 1, Argv: c.Commands[0].Argv, Outcome: engine.HostCheckExited, ExitCode: 1, Output: []byte("failure output")})
				return 1, nil
			}
			recipe, err := verify.ParseRecipe([]byte(testRecipe))
			landingOK(t, err)
			l.recipe = verify.RecipeDigest([]byte(testRecipe))
			if _, err := l.verify(ctx, t.TempDir(), recipe); err == nil || calls != 1 {
				t.Fatal("advanced beyond a failed intermediate check", calls, err)
			}
			var retained bool
			for _, data := range runtime.artifacts.(reviewInstructionBlobs) {
				var check landingCheck
				if json.Unmarshal(data, &check) == nil && check.Class == domain.BackendCordonedHostProcess && len(check.Commands) == 1 && string(check.Commands[0].Output) == "failure output" {
					retained = true
				}
			}
			if !retained {
				t.Fatal("lost intermediate check evidence")
			}
			runtime.check = good
			mint := a.mint
			a.mint = func(context.Context, string, domain.AutomationHolder, domain.AutomationAction) (publish.InstallationToken, error) {
				return publish.InstallationToken{}, errors.New("token unavailable")
			}
			if err := r.refreshLanding(ctx, &p); err == nil || runTestGit(t, remote, "rev-parse", "change") != head {
				t.Fatal("unsent update reported success", err)
			}
			a.mint = mint
			f.now = f.now.Add(g.Backoff + 300*time.Millisecond)
			reselect(&p)
			landingOK(t, a.st.Read(ctx, func(tx *store.ReadTx) error {
				backlog, err := a.automationBacklog(ctx, tx, h.Scope)
				if err != nil {
					return err
				}
				if _, held, err := tx.RepairSlot(ctx, 42, 11); err != nil || held {
					t.Fatal("unsent update kept the writer slot", err)
				}
				if !canRetryLanding(ctx, tx, &landingPass{snap: automationSnapshot{selection: p.next}}, backlog) {
					t.Fatal("unsent update cannot be retried")
				}
				return nil
			}))
		}
		if err := r.refreshLanding(ctx, &p); (n < 2) != (err == nil) || n == 2 && !errors.Is(err, domain.ErrAutomationUnsupported) {
			t.Fatal(n, p.failure, err)
		}
		if runTestGit(t, remote, "rev-parse", "change") != replay.Head {
			t.Fatal("push missing")
		}
		if n == 2 {
			var candidate landingCandidate
			landingOK(t, a.st.Read(ctx, func(tx *store.ReadTx) error {
				entry, err := tx.GetInbox(ctx, fmt.Sprintf("landing/v1/candidate/%s/%d", id, selected.Serial+1))
				if err != nil {
					return err
				}
				return json.Unmarshal(entry.Payload, &candidate)
			}))
			if candidate.Head != pull.HeadSHA || candidate.Selection.Tip != tip || candidate.Tree != replay.Tree || candidate.Review == "" || candidate.Checks == "" {
				t.Fatal("wrong verified candidate", candidate)
			}
			l := landingRefresh{ActiveResourceReconciler: &r, landingPass: &p, selected: candidate.Selection, scrutiny: candidate.Scrutiny, evidence: candidate.Replay, deadline: f.now.Add(time.Minute)}
			reselect(&p)
			landingOK(t, a.st.Read(ctx, func(tx *store.ReadTx) error {
				var err error
				l.selected, err = tx.LandingSelection(ctx, 42)
				return err
			}))
			_, err = l.fresh(ctx)
			landingOK(t, err)
			clean := runtime.review
			runtime.review = func(ctx context.Context, id domain.Digest, read engine.ReadJudgmentFacts, co engine.PublicationCheckout) (exec.ReviewResult, error) {
				result, err := clean(ctx, id, read, co)
				result.Findings = []domain.Finding{{ID: "finding", Location: &domain.FindingLocation{Path: "src/use.go"}, Source: "review", Severity: domain.FindingSeverityP3, Message: "Choose an API", RawText: "Choose an API", CreatedAt: f.now}}
				return result, err
			}
			a.reader = nil
			for range 2 {
				reselect(&p)
				if err := r.refreshLanding(ctx, &p); err == nil {
					t.Fatal("finding left the approval usable")
				}
			}
			landingOK(t, a.st.Read(ctx, func(tx *store.ReadTx) error {
				slot, _, err := tx.RepairSlot(ctx, 42, 11)
				if err != nil {
					return err
				}
				history, err := tx.LandingTransitions(ctx, id)
				if err != nil {
					return err
				}
				if slot.Decision == "" || len(history) != 3 || history[2].HandBack == nil || *history[2].HandBack != slot.Decision || history[2].Head != pull.HeadSHA {
					t.Fatal("finding did not record one hand-back", slot, history)
				}
				return nil
			}))
			break
		}
		key, err := effect.Key()
		landingOK(t, err)
		if !errors.Is(a.Dispatch(ctx, key), domain.ErrAutomationDenied) {
			t.Fatal("generic dispatch allowed")
		}
		snap := automationSnapshot{control: control}
		landingOK(t, a.st.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			snap.selection, err = tx.LandingSelection(ctx, 42)
			return err
		}))
		if n > 0 {
			f.now = f.now.Add(time.Second)
		}
		push := domain.AutomationEvent{Scope: h.Scope, PR: e.PR, ID: fmt.Sprintf("push-%d", n), Kind: domain.HeadChangeObserved, At: f.now.Truncate(time.Second), Position: f.now.Unix(), Push: &domain.AutomationPush{Before: pull.HeadSHA, After: replay.Head, ActorID: h.BotID}}
		pull.HeadSHA = replay.Head
		runTestGit(t, remote, "update-ref", "refs/pull/11/head", pull.HeadSHA)
		events = append(events, push)
		f.decision.Landing = new(inventory())
		f.publish()
		if err := r.recoverLanding(ctx, watch, snap, []publish.AutomationPull{pull}); err == nil {
			t.Fatal("accepted remote SHA alone")
		}
		landingOK(t, a.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
			var err error
			progress, err = tx.AutomationProgress(ctx, h.Scope)
			if err != nil {
				return err
			}
			progress.Revision++
			progress.Through = push.Position
			if n == 1 {
				return tx.AdvanceAutomationProgress(ctx, progress)
			}
			return tx.ObserveAutomation(ctx, push, &progress)
		}))
		events[n].Push.ActorID++
		f.decision.Landing = new(inventory())
		f.publish()
		if err := r.recoverLanding(ctx, watch, snap, []publish.AutomationPull{pull}); err == nil {
			t.Fatal("accepted a foreign push")
		}
		events[n].Push.ActorID--
		f.decision.Landing = new(inventory())
		f.publish()
		if n == 1 {
			landingOK(t, a.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
				attempts, err := tx.AutomationAttempts(ctx, key)
				if err != nil {
					return err
				}
				intent := attempts[len(attempts)-1].Intent
				_, err = tx.ReconcileAutomation(ctx, domain.AutomationReceipt{Attempt: delegationID(t, intent), Payload: intent.Payload, Observed: f.now, Landing: &domain.LandingReceipt{Evidence: delegationID(t, push), ResultHead: push.Push.After}})
				return err
			}))
			closed := []publish.AutomationPull{{Number: pull.Number, UpdatedAt: push.At}}
			reader := closedLandingReader(t, push)
			a.reader = func() *publish.AutomationReader { return reader }
			f.decision.Landing.OpenPulls, err = openPullDigest(closed)
			landingOK(t, err)
			f.publish()
			landingOK(t, r.recoverLanding(ctx, watch, snap, closed))
		} else {
			landingOK(t, r.recoverLanding(ctx, watch, snap, []publish.AutomationPull{pull}))
		}
		landingOK(t, r.recoverLanding(ctx, watch, snap, []publish.AutomationPull{pull}))
		landingOK(t, a.st.Read(ctx, func(tx *store.ReadTx) error {
			_, _, err := tx.JudgmentOccurrence(ctx, id, g.Bounds.Policy)
			return err
		}))
		if n == 0 {
			tip = runTestGit(t, remote, "commit-tree", runTestGit(t, remote, "rev-parse", "main^{tree}"), "-p", tip, "-m", "Advance tip")
			runTestGit(t, remote, "update-ref", "refs/heads/main", tip)
			f.now = f.now.Add(engine.JudgmentWindow + time.Minute)
			f.decision.Expires = f.now.Add(25 * time.Second)
		}
		replay = fetch(tip, pull.HeadSHA)
	}
	if checks != 6 || reviews != 5 {
		t.Fatal(checks, reviews)
	}
}
