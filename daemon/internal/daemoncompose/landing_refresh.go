package daemoncompose

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

type landingRuntime struct {
	git           *engine.GitPublicationTransport
	check         func(context.Context, engine.HostCheck) (int, error)
	review        func(context.Context, domain.Digest, engine.ReadJudgmentFacts, engine.PublicationCheckout) (exec.ReviewResult, error)
	artifacts     engine.ArtifactStore
	configuration domain.Digest
	recipes       map[domain.Digest]bool
}

type landingRefresh struct {
	*ActiveResourceReconciler
	*landingPass
	selected store.LandingSelection
	checkout engine.PublicationCheckout
	replay   publish.LandingReplay
	profile  domain.AutomationTrustProfile
	policy   string
	expected []domain.LandingTreeChange
	priorTip string
	recipe   domain.Digest
	scrutiny domain.Digest
	evidence domain.Digest
	deadline time.Time
}

type landingCandidate struct {
	Selection                        store.LandingSelection
	Replay, Checks, Review, Scrutiny domain.Digest
	Head, Tree                       string
}

type landingRound struct {
	Head, Tip string
	Deadline  time.Time
}

func keepLanding(ctx context.Context, tx *store.InternalTx, key string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	entry, _, err := tx.RecordInbox(ctx, "landing/v1/"+key, "landing-refresh", data)
	if err == nil && (entry.Kind != "landing-refresh" || !bytes.Equal(entry.Payload, data)) {
		return store.ErrStaleWrite
	}
	return err
}

func (l *landingRefresh) retain(v any) (domain.Digest, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	id := domain.Digest(contentaddr.Sum(data))
	_, err = l.landing.artifacts.Put(id, bytes.NewReader(data))
	return id, err
}

func (r *ActiveResourceReconciler) refreshLanding(ctx context.Context, p *landingPass) error {
	l := landingRefresh{ActiveResourceReconciler: r, landingPass: p, expected: p.chosen.Proposed}
	if _, busy := r.automation.active.LoadOrStore(p.watch.Scope.RepositoryID, true); busy {
		return store.ErrStaleWrite
	}
	defer r.automation.active.Delete(p.watch.Scope.RepositoryID)
	err := r.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		var err error
		l.selected, err = tx.LandingSelection(ctx, p.watch.Scope.RepositoryID)
		if err != nil {
			return err
		}
		if l.selected.Serial != p.next.Serial+1 || l.selected.Occurrence != p.chosen.Request.Occurrence || l.selected.Advice != p.chosen.Advice {
			l.selected = store.LandingSelection{}
			return store.ErrStaleWrite
		}
		return l.load(ctx, tx)
	})
	if err == nil {
		limited, cancel := context.WithTimeout(ctx, l.deadline.Sub(r.Now()))
		defer cancel()
		err = l.prepare(limited)
	}
	if err == nil {
		return nil
	}
	if l.selected.Occurrence == "" {
		return err
	}
	reason := "Repeat the landing scan and verify current authority, refs, policy, and approval"
	if p.failure != "" {
		reason = p.failure
	}
	return errors.Join(err, r.landingHold(context.WithoutCancel(ctx), p.watch.Scope, l.selected, reason))
}

func (r *ActiveResourceReconciler) landingHold(ctx context.Context, s domain.AutomationScope, selected store.LandingSelection, reason string) error {
	return r.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		progress, err := tx.AutomationProgress(ctx, s)
		if err != nil {
			return err
		}
		selected.Advice = ""
		selected.Holds = append([]string{fmt.Sprintf("PR #%d: %s", selected.PR, reason)}, selected.Holds...)
		if len(selected.Holds) > 100 {
			selected.Holds = selected.Holds[:100]
			selected.OmittedHolds++
		}
		return tx.SaveLandingSelection(ctx, progress, selected)
	})
}

func (l *landingRefresh) load(ctx context.Context, tx *store.InternalTx) error {
	s := l.selected
	p := l.chosen
	var err error
	l.profile, err = tx.LatestTrustProfile(ctx, l.watch.Repo)
	if err != nil {
		return err
	}
	if l.profile.ProfileDigest != p.Bounds.Profile || l.profile.Review.ConfigDigest != l.landing.configuration {
		return domain.ErrAutomationDenied
	}
	limit := 12
	if b := p.Occurrence.Landing.Binding; b != nil {
		d, err := tx.GetWorkUnitDeclaration(ctx, b.UnitID)
		if err != nil {
			return err
		}
		policy, err := tx.GetResolvedPolicy(ctx, d.RunID)
		if err != nil {
			return err
		}
		slices.SortFunc(policy.Keys, func(a, b domain.PolicyKey) int { return strings.Compare(a.Key, b.Key) })
		data, err := json.Marshal(policy.Keys)
		if err != nil {
			return err
		}
		l.policy = string(data)
		convergence, err := tx.ReviewConvergencePolicy(ctx, d.RunID)
		if err != nil {
			return err
		}
		limit = min(limit, convergence.HardRoundLimit)
	} else {
		l.failure = "Supply trusted policy and whole-change evidence for the external PR"
		if err = l.automation.readFile("evidence/"+contentaddr.Hex(string(p.Bounds.Policy)), &l.policy); err != nil {
			return err
		}
	}
	if domain.Digest(contentaddr.Sum([]byte(l.policy))) != p.Bounds.Policy {
		return domain.ErrAutomationDenied
	}
	history, err := tx.LandingTransitions(ctx, s.Occurrence)
	if err != nil {
		return err
	}
	if len(history) > 0 {
		step, err := tx.PreviousLandingStep(ctx, history[len(history)-1])
		if err != nil {
			return err
		}
		l.expected, l.priorTip = step.Changes, step.Tip
	}
	l.failure = "Review the exhausted landing time or round budget"
	now := l.Now().UTC()
	if _, err = tx.GetInbox(ctx, "landing/v1/"+verifiedLanding(s)); err == nil {
		l.deadline, l.failure = now.Add(engine.JudgmentWindow), ""
		return nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	for n := range limit {
		key := fmt.Sprintf("round/%s/%d", s.Occurrence, n)
		entry, err := tx.GetInbox(ctx, "landing/v1/"+key)
		if errors.Is(err, store.ErrNotFound) {
			l.deadline = now.Add(engine.JudgmentWindow)
			if err = keepLanding(ctx, tx, key, landingRound{s.Head, s.Tip, l.deadline}); err != nil {
				return err
			}
			l.failure = ""
			return nil
		}
		if err != nil {
			return err
		}
		var round landingRound
		if err = json.Unmarshal(entry.Payload, &round); err != nil {
			return err
		}
		if round.Head != s.Head || round.Tip != s.Tip {
			continue
		}
		if !now.Before(round.Deadline) {
			return engine.ErrJudgmentHeld
		}
		l.deadline = round.Deadline
		l.failure = ""
		return nil
	}
	return engine.ErrJudgmentHeld
}

func (l *landingRefresh) prepare(ctx context.Context) (err error) {
	s := l.selected
	l.failure = "Verify the fetched PR, approved tree, declared paths, and protected controls"
	dir, err := os.MkdirTemp("", "freeside-landing-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	l.checkout, err = l.landing.git.FetchBase(ctx, l.watch.Repo, l.inventory.Target.Branch, s.Tip, filepath.Join(dir, "checkout"))
	if err != nil {
		return err
	}
	replay, problem := l.landing.git.ReplayLanding(ctx, l.checkout, l.watch.Scope.RepositoryID, s.PR, s.Head)
	l.replay = replay
	l.evidence, err = l.retain(replay)
	if err != nil {
		return err
	}
	if err = l.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return keepLanding(ctx, tx, fmt.Sprintf("replay/%s/%d", s.Occurrence, s.Serial), l.evidence)
	}); err != nil {
		return err
	}
	if !engine.ApprovedLanding(replay, l.expected, l.chosen.Protected, l.chosen.Occurrence.Landing.DeclaredScope, l.chosen.Allowed) || l.priorTip != "" && l.priorTip != replay.Fork {
		return errors.Join(problem, domain.ErrAutomationDenied)
	}
	if errors.Is(problem, publish.ErrLandingDecision) {
		return l.handBack(ctx, ambiguousReplay, "", "")
	}
	if problem != nil {
		return problem
	}
	if !engine.AuditLanding(replay, l.expected, l.chosen.Protected, l.chosen.Occurrence.Landing.DeclaredScope, l.chosen.Allowed) {
		return domain.ErrAutomationDenied
	}
	l.failure = "Approve the current tip recipe and verify every replayed commit"
	raw, err := verify.ReadRecipeAtCommit(ctx, "git", l.checkout.Dir(), s.Tip)
	if err != nil {
		return err
	}
	recipe, err := verify.ParseRecipe(raw)
	if err != nil || len(recipe.Commands) == 0 {
		return errors.Join(err, domain.ErrAutomationDenied)
	}
	l.recipe = verify.RecipeDigest(raw)
	l.failure = "Obtain independent evidence that the approver reviewed all current advisories"
	l.scrutiny, err = l.advisories(ctx)
	if err != nil {
		return err
	}
	if _, err = l.fresh(ctx); err != nil {
		return err
	}
	l.failure = "Verify every replayed commit with the approved tip recipe on a cordoned host"
	checks, err := l.verify(ctx, dir, recipe)
	if err != nil {
		return err
	}
	l.failure = "Obtain a complete independent review on the verified candidate"
	input := engine.JudgmentFacts{Scope: l.watch.Scope, PR: s.PR, Repository: l.watch.Repo, BaseRef: l.pull.BaseRef, Base: s.Tip, Head: s.Head, Policy: l.policy, Evidence: map[string]string{"replay": string(l.evidence), "scrutiny": string(l.scrutiny)}, Review: &engine.VerifiedCandidate{BaseSHA: s.Tip, HeadSHA: replay.Head, Verification: checks}}
	review, err := l.landing.review(ctx, s.Occurrence, func(ctx context.Context) (engine.JudgmentFacts, error) {
		_, err := l.fresh(ctx)
		return input, err
	}, l.checkout)
	if err != nil {
		return err
	}
	if review.Validate() != nil || review.ConfigurationDigest != l.profile.Review.ConfigDigest || review.Findings == nil || review.HeadSHA != replay.Head || review.BaseSHA != s.Tip || review.Admission.Automation == nil || review.Admission.Automation.Occurrence != s.Occurrence {
		return domain.ErrAutomationDenied
	}
	reviewID, err := l.retain(review)
	if err != nil {
		return err
	}
	if len(review.Findings) > 0 {
		return l.handBack(ctx, "Independent review found issues that require a decision on the approved change.", checks.EvidenceSnapshotDigest, reviewID)
	}
	candidate := landingCandidate{Selection: s, Head: replay.Head, Tree: replay.Tree, Replay: l.evidence, Checks: checks.EvidenceSnapshotDigest, Review: reviewID, Scrutiny: l.scrutiny}
	if replay.Head != s.Head {
		l.failure = "Reconcile the leased update against independently witnessed ref history before retrying"
		return l.dispatch(ctx, candidate)
	}
	l.failure = "Refresh CI, findings, approval, and the current tip before using the candidate"
	live, err := l.fresh(ctx)
	if err != nil {
		return err
	}
	if err = l.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := l.current(ctx, &tx.ReadTx, live); err != nil {
			return err
		}
		if err := keepLanding(ctx, tx, verifiedLanding(s), landingRound{Head: s.Head, Tip: s.Tip}); err != nil {
			return err
		}
		return keepLanding(ctx, tx, fmt.Sprintf("candidate/%s/%d", s.Occurrence, s.Serial), candidate)
	}); err != nil {
		return err
	}
	return l.merge(ctx, candidate)
}

func verifiedLanding(s store.LandingSelection) string {
	return fmt.Sprintf("verified/%s/%s/%s", s.Occurrence, s.Head, s.Tip)
}

func (l *landingRefresh) advisories(ctx context.Context) (domain.Digest, error) {
	if l.Pull == nil || l.Review == nil || l.reviewInvalidate == nil {
		return "", domain.ErrAutomationUnsupported
	}
	pull, err := l.Pull(ctx, l.watch.Repo, l.selected.PR)
	if err != nil || pull.Number != l.selected.PR || pull.State != "open" || pull.Merged || pull.BaseRepoID != l.watch.Scope.RepositoryID ||
		pull.HeadSHA != l.selected.Head || "refs/heads/"+pull.HeadRef != l.pull.HeadRef || "refs/heads/"+pull.BaseRef != l.pull.BaseRef {
		return "", errors.Join(err, store.ErrStaleWrite)
	}
	var ready domain.Digest
	if binding := l.chosen.Occurrence.Landing.Binding; binding != nil {
		err := l.Store.Read(ctx, func(tx *store.ReadTx) error {
			unit, err := tx.GetWorkUnitDeclaration(ctx, binding.UnitID)
			if err != nil {
				return err
			}
			id, err := tx.PublishedProductionReadyItemID(ctx, unit.RunID)
			if err != nil {
				return err
			}
			card, err := tx.GetAttentionItem(ctx, id)
			if err != nil {
				return err
			}
			ready, err = domain.AutomationDigest(card)
			return err
		})
		if err != nil {
			return "", err
		}
	}
	l.reviewInvalidate(l.watch.Repo, l.selected.PR)
	review, err := l.Review(ctx, l.watch.Repo, l.selected.PR)
	if err != nil || review.NotModified {
		return "", errors.Join(err, domain.ErrAutomationDenied)
	}
	if review.ReactionsUnavailable {
		return "", domain.ErrAutomationDenied
	}
	return l.retain(struct {
		Occurrence, Approval, Replay, Ready domain.Digest
		Tip, Description                    string
		Actor                               int64
		Review                              publish.PullReviewObservation
	}{l.selected.Occurrence, l.selected.GrantEvidence, l.evidence, ready, l.selected.Tip, pull.Body, l.facts.ActorID, review})
}

func (l *landingRefresh) fresh(ctx context.Context) (automationAdmission, error) {
	var zero automationAdmission
	s := l.selected
	target, err := l.reader.LandingTarget(ctx, l.watch)
	if err != nil || target != l.inventory.Target {
		return zero, errors.Join(err, store.ErrStaleWrite)
	}
	pulls, err := l.discoverAutomation(ctx, l.watch)
	if err != nil {
		return zero, err
	}
	open, err := openPullDigest(pulls)
	if err != nil || open != l.inventory.OpenPulls {
		return zero, errors.Join(err, store.ErrStaleWrite)
	}
	facts, err := l.reader.LandingFacts(ctx, l.watch, l.pull, s.Event, target)
	if err != nil || !reflect.DeepEqual(l.facts, facts) {
		return zero, errors.Join(err, store.ErrStaleWrite)
	}
	id, err := l.advisories(ctx)
	if err != nil || id != l.scrutiny {
		return zero, errors.Join(err, store.ErrStaleWrite)
	}
	q := automationChallenge{Scope: l.watch.Scope, Revision: s.ControlRevision, Snapshot: l.chosen.Occurrence.Snapshot, Operation: "landing-scrutiny", Payload: id}
	live, err := l.automation.admit(ctx, q)
	if err != nil {
		return zero, err
	}
	err = l.Store.Read(ctx, func(tx *store.ReadTx) error { return l.current(ctx, tx, live) })
	return live, err
}

func (l *landingRefresh) current(ctx context.Context, tx *store.ReadTx, live automationAdmission) error {
	if err := tx.RequireUnattendedOperationOpen(ctx); err != nil {
		return err
	}
	p, s := l.chosen, l.selected
	a := l.automation
	if !l.Now().Before(l.deadline) || !reflect.DeepEqual(live.Landing, &l.inventory) || live.Transfer != l.live.Transfer || live.SharedTransfer != l.live.SharedTransfer || live.Fence != l.live.Fence || live.Epoch != l.live.Epoch || live.Challenge.Consent != l.live.Challenge.Consent || !live.coversEvent(p.Occurrence.Event) {
		return store.ErrStaleWrite
	}
	selected, err := tx.LandingSelection(ctx, l.watch.Scope.RepositoryID)
	if err != nil || !reflect.DeepEqual(selected, s) {
		return errors.Join(err, store.ErrStaleWrite)
	}
	progress, err := tx.AutomationProgress(ctx, l.watch.Scope)
	if err != nil || progress.Revision != s.CoverageRevision || len(progress.Gaps) > 0 {
		return errors.Join(err, store.ErrStaleWrite)
	}
	c, err := tx.CurrentAutomationControl(ctx, l.watch.Scope)
	if err != nil || c.Revision != s.ControlRevision || !c.Enabled || c.Paused || !l.pin.Matches(c) {
		return errors.Join(err, store.ErrStaleWrite)
	}
	project, protected, err := a.verify(ctx, tx, live)
	if err != nil || !slices.Equal(protected, p.Protected) || !slices.Equal(project.AllowedPaths, p.Allowed) || project.Repo != l.watch.Repo || strings.TrimPrefix(project.BaseRef, "refs/heads/") != l.inventory.Target.Branch {
		return errors.Join(err, store.ErrStaleWrite)
	}
	latest, err := tx.LastAutomationSnapshot(ctx, l.watch.Scope)
	if err != nil || !reflect.DeepEqual(latest, l.latest) || !live.consent.Enrollment.Covers(latest, live.Snapshot) {
		return errors.Join(err, store.ErrStaleWrite)
	}
	if err = tx.CheckAutomationSnapshotRevocations(ctx, latest); err != nil {
		return err
	}
	if err = a.checkPin(ctx, tx, live, l.pin); err != nil {
		return fmt.Errorf("landing pin: %w", err)
	}
	grant := l.inventory.Grants[s.Event].Grant
	witness, err := a.witnessedGrant(live, grant)
	if err != nil || witness != s.GrantEvidence {
		return errors.Join(err, domain.ErrAutomationDenied)
	}
	selectedInventory, err := domain.AutomationDigest(l.inventory)
	if err != nil {
		return err
	}
	for _, id := range []domain.Digest{grant.Witness, selectedInventory, l.inventory.Target.Policy, l.inventory.Release, l.scrutiny, l.evidence} {
		if revoked, err := tx.AutomationRevoked(ctx, id); err != nil || revoked {
			return errors.Join(err, domain.ErrAutomationDenied)
		}
	}
	if err = tx.CheckLandingBinding(ctx, *p, time.Unix(progress.Through, 0)); err != nil {
		return err
	}
	if _, _, err = tx.JudgmentOccurrence(ctx, s.Occurrence, p.Bounds.Policy); err != nil {
		return fmt.Errorf("landing judgment: %w", err)
	}
	if l.recipe != "" {
		if err := engine.CheckOccurrenceRecipe(ctx, tx, project, l.landing.recipes, l.recipe); err != nil {
			return err
		}
		approved, err := tx.EffectiveApprovedRecipes(ctx, l.watch.Scope.RepositoryID)
		if err != nil || !approved[l.recipe] {
			return errors.Join(err, domain.ErrUnapprovedRecipe)
		}
	}
	return nil
}

const ambiguousReplay = "The landed changes do not dictate a unique conflict resolution."

func (l *landingRefresh) handBack(ctx context.Context, reason string, checks, review domain.Digest) error {
	l.failure = "Confirm the reason, approval withdrawal, and rework label on this head"
	s := l.selected
	var err error
	if l.scrutiny == "" {
		l.scrutiny, err = l.advisories(ctx)
		if err != nil {
			return err
		}
	}
	live, err := l.fresh(ctx)
	if err != nil {
		return err
	}
	evidence, err := l.retain(struct {
		Reason                           string
		Replay, Scrutiny, Checks, Review domain.Digest
	}{reason, l.evidence, l.scrutiny, checks, review})
	if err != nil {
		return err
	}
	err = l.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := l.current(ctx, &tx.ReadTx, live); err != nil {
			return err
		}
		return l.recordDecision(ctx, tx, reason, evidence)
	})
	if err != nil {
		return err
	}
	return l.automation.ReportHandBack(ctx, s.Occurrence)
}

func (l *landingRefresh) recordDecision(ctx context.Context, tx *store.InternalTx, reason string, evidence domain.Digest) error {
	s := l.selected
	d := domain.LandingHandBack{Occurrence: s.Occurrence, Head: s.Head, Evidence: evidence, Reason: reason, RequiresDecision: true}
	tr := domain.LandingTransition{Occurrence: s.Occurrence, Sequence: int64(len(l.chosen.Pushes) + 1), Predecessor: s.Head, Head: s.Head, Tip: s.Tip, ActorID: l.pin.Holder.BotID, TreeChanges: l.evidence, Verification: evidence, Review: evidence}
	return tx.DecideHandBack(ctx, d, tr)
}
