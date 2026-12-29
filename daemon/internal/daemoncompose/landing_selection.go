package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type landingReader interface {
	LandingTarget(context.Context, publish.AutomationWatch) (publish.LandingTarget, error)
	LandingFacts(context.Context, publish.AutomationWatch, publish.AutomationPull, string, publish.LandingTarget) (publish.LandingFacts, error)
}

func openPullDigest(pulls []publish.AutomationPull) (domain.Digest, error) {
	var open []publish.AutomationPull
	for _, p := range pulls {
		if p.Open {
			open = append(open, p)
		}
	}
	return domain.AutomationDigest(open)
}

type landingPass struct {
	chosen    *store.LandingProof
	pull      publish.AutomationPull
	watch     publish.AutomationWatch
	reader    landingReader
	snap      automationSnapshot
	pin       domain.AutomationSnapshot
	latest    domain.AutomationSnapshot
	live      automationAdmission
	inventory engine.LandingInventory
	facts     publish.LandingFacts
	next      store.LandingSelection
	other     []string
	failure   string
}

func (p *landingPass) hold(pr int, reason string) {
	p.next.Holds = append([]string{fmt.Sprintf("PR #%d: %s", pr, reason)}, p.next.Holds...)
}

func (p *landingPass) exclude(pr int, reason string) {
	if pr == p.snap.selection.PR {
		p.hold(pr, reason)
		return
	}
	p.other = append(p.other, fmt.Sprintf("PR #%d: %s", pr, reason))
}

func (p *landingPass) save(ctx context.Context, tx *store.InternalTx) error {
	next := p.next
	next.Holds = append(next.Holds, p.other...)
	const maxHolds = 100
	if len(next.Holds) > maxHolds {
		next.OmittedHolds = len(next.Holds) - maxHolds
		next.Holds = next.Holds[:maxHolds]
	}
	return tx.SaveLandingSelection(ctx, p.snap.progress, next)
}

func (r *ActiveResourceReconciler) selectLanding(ctx context.Context, w publish.AutomationWatch, snap automationSnapshot, pulls []publish.AutomationPull, candidates []automationCandidate) error {
	pass := landingPass{watch: w, snap: snap, next: snap.selection}
	pass.next.Advice = ""
	pass.next.Holds = nil
	pass.next.OmittedHolds = 0
	if err := r.chooseLanding(ctx, &pass, pulls, candidates); err != nil {
		if pass.failure == "" {
			pass.failure = "Selection unavailable. Refresh independent admission, grant evidence, binding, and the complete repository scan"
		}
		reasons := append([]string{pass.failure}, pass.next.Holds...)
		pass.next = snap.selection
		pass.next.Advice, pass.next.OmittedHolds, pass.next.Holds = "", 0, reasons
		if saveErr := r.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
			return pass.save(ctx, tx)
		}); saveErr != nil {
			return saveErr
		}
		return err
	}
	if pass.chosen != nil && r.landing != nil {
		return r.refreshLanding(ctx, &pass)
	}
	return nil
}

func (r *ActiveResourceReconciler) chooseLanding(ctx context.Context, p *landingPass, pulls []publish.AutomationPull, candidates []automationCandidate) error {
	w := p.watch
	open, err := openPullDigest(pulls)
	if err != nil {
		return err
	}
	active := p.snap.selection
	resume := slices.ContainsFunc(candidates, func(c automationCandidate) bool {
		return c.Pull.Number == active.PR && c.Grant.ID == active.Event
	})
	err = r.Store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		p.latest, err = tx.LastAutomationSnapshot(ctx, w.Scope)
		if err != nil {
			return err
		}
		p.pin = p.latest
		if resume {
			o, err := tx.AutomationOccurrence(ctx, active.Occurrence)
			if err != nil {
				return err
			}
			p.pin, err = tx.AutomationSnapshot(ctx, o.Snapshot)
			return err
		}
		return err
	})
	if err != nil {
		return err
	}
	pin, err := domain.AutomationDigest(p.pin)
	if err != nil {
		return err
	}
	q := automationChallenge{Scope: w.Scope, Revision: p.snap.control.Revision, Snapshot: pin, Operation: "landing-observe", Payload: open}
	p.live, err = r.automation.admit(ctx, q)
	if err != nil {
		return err
	}
	if p.live.Landing == nil || p.live.Designation != p.snap.control.Designation || p.live.Landing.Holder != p.live.Designation || p.live.Landing.OpenPulls != open {
		return domain.ErrAutomationDenied
	}
	if err = r.Store.Read(ctx, func(tx *store.ReadTx) error {
		project, _, err := r.automation.verify(ctx, tx, p.live)
		if err != nil || project.Repo != w.Repo {
			return domain.ErrAutomationDenied
		}
		return r.automation.checkPin(ctx, tx, p.live, p.pin)
	}); err != nil {
		return err
	}
	p.reader = r.landingReader(p.live.Designation)
	target, err := p.reader.LandingTarget(ctx, w)
	if err != nil || p.live.Landing.Target != target {
		return store.ErrStaleWrite
	}
	p.inventory = *p.live.Landing
	byPR := map[int]automationCandidate{}
	var eligible []domain.AutomationEvent
	for _, c := range candidates {
		pull := c.Pull
		if pull.Number == active.PR && (pull.BaseRef != "refs/heads/"+target.Branch || target.HandedBack(pull.Labels)) {
			resume = false
		}
		witness, witnessed := p.inventory.Grants[c.Grant.ID]
		switch {
		case pull.Draft:
			p.exclude(pull.Number, "Mark the draft ready")
		case pull.HeadRepositoryID != w.Scope.RepositoryID || pull.BaseRef != "refs/heads/"+target.Branch:
			p.exclude(pull.Number, "Use a same-repository branch targeting the default branch")
		case target.HandedBack(pull.Labels):
			p.exclude(pull.Number, "Resolve rework and obtain fresh approval")
		case len(p.inventory.OwnerOrder) == 0 && witnessed && reflect.DeepEqual(witness.Grant.Event, c.Grant) && !witness.PrerequisitesMerged:
			p.exclude(pull.Number, "Verify all prerequisites have merged")
		default:
			byPR[pull.Number] = c
			eligible = append(eligible, c.Grant)
		}
	}
	for _, pull := range pulls {
		if pull.Open && !pull.Approved {
			p.exclude(pull.Number, "Obtain fresh approval")
		}
	}
	if !resume {
		p.next = store.LandingSelection{Serial: active.Serial, Holds: p.next.Holds}
	}
	order, known := engine.LandingOrderFor(eligible, p.inventory.OwnerOrder)
	var proof *store.LandingProof
	var considered int
	switch {
	case !known:
		p.next.Holds = append([]string{"Resolve approval ties or supply authenticated order for the current grants"}, p.next.Holds...)
	case !resume && p.pin.Revision != p.latest.Revision:
		p.next.Holds = append([]string{"Refresh the released selection under the latest snapshot"}, p.next.Holds...)
	case resume:
		if c, ok := byPR[active.PR]; ok {
			considered = active.PR
			if order[0] != active.PR {
				p.hold(active.PR, "Reconcile the active selection with the new approval order")
			} else {
				proof, err = r.evaluateLanding(ctx, p, c, active.Occurrence, active.OwnerOrder)
			}
		}
	case len(order) > 0:
		var override []int
		if len(p.inventory.OwnerOrder) > 0 {
			override = order
		}
		considered = order[0]
		proof, err = r.evaluateLanding(ctx, p, byPR[considered], "", override)
	}
	if err != nil {
		return err
	}
	for _, e := range eligible {
		if considered != e.PR {
			p.exclude(e.PR, "Wait for earlier selections and refresh the repository")
		}
	}
	again, err := r.discoverAutomation(ctx, w)
	if err != nil {
		return err
	}
	check, err := p.reader.LandingTarget(ctx, w)
	if err != nil || check != target || !reflect.DeepEqual(again, pulls) {
		return store.ErrStaleWrite
	}
	q.Operation = "landing-select"
	q.Payload, err = domain.AutomationDigest(p.inventory)
	if err != nil {
		return err
	}
	final, err := r.automation.admit(ctx, q)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(final.Landing, p.live.Landing) || final.Epoch != p.live.Epoch || final.Fence != p.live.Fence || final.Transfer != p.live.Transfer || final.SharedTransfer != p.live.SharedTransfer || final.Challenge.Consent != p.live.Challenge.Consent || !reflect.DeepEqual(final.RepairSlots, p.live.RepairSlots) {
		return store.ErrStaleWrite
	}
	if proof != nil {
		c := byPR[proof.Request.PR]
		facts, err := p.reader.LandingFacts(ctx, w, c.Pull, c.Grant.ID, target)
		if err != nil || !reflect.DeepEqual(p.facts, facts) {
			p.hold(c.Pull.Number, "Recheck current approver permission and refresh changed candidate evidence")
			proof = nil
		}
	}
	return r.Store.WriteInternal(ctx, func(tx *store.InternalTx) error { return r.commitLanding(ctx, tx, p, final, proof) })
}

func (r *ActiveResourceReconciler) evaluateLanding(ctx context.Context, p *landingPass, c automationCandidate, resume domain.Digest, order []int) (*store.LandingProof, error) {
	e := c.Grant
	if !p.live.coversEvent(e) || e.Position <= p.snap.progress.Cutoff || e.Position > p.snap.progress.Through {
		p.hold(e.PR, "Confirm adoption, hand-back, repair release, and observation coverage")
		return nil, nil
	}
	w, ok := p.inventory.Grants[e.ID]
	if !ok {
		p.hold(e.PR, "Obtain independently witnessed approval and complete ref history")
		return nil, nil
	}
	grant, err := r.automation.witnessedGrant(p.live, w.Grant)
	if err != nil {
		p.hold(e.PR, "Supply both independent event-time grant signatures or obtain fresh approval")
		return nil, nil
	}
	req := store.ReadinessRequest{Scope: e.Scope, PR: e.PR, Tip: p.inventory.Target.Tip, Occurrence: resume, Admission: store.ReadinessAdmission{Snapshot: p.live.Challenge.Snapshot, InstalledBuild: p.live.Challenge.Build, Decision: p.inventory.Release}}
	var first *publish.LandingFacts
	result, err := r.Store.EvaluateReadiness(ctx, func(ctx context.Context) (store.ReadinessRequest, error) {
		facts, err := p.reader.LandingFacts(ctx, p.watch, c.Pull, e.ID, p.inventory.Target)
		if err != nil {
			return req, err
		}
		if first != nil && !reflect.DeepEqual(*first, facts) {
			return req, store.ErrStaleWrite
		}
		first = &facts
		req.Facts = facts.Facts
		return req, nil
	})
	if err != nil {
		p.hold(e.PR, "Refresh current facts, pin, and confirmed transitions before retrying readiness")
		return nil, nil
	}
	if reason := p.inventory.LandingHold(c.Pull, e, *first, resume != "", result.Advice); reason != "" {
		p.hold(e.PR, reason)
		return nil, nil
	}
	p.facts = *first
	p.pull = c.Pull
	if err = r.refreshLandingPrerequisites(ctx, p.watch, e.PR, time.Unix(p.snap.progress.Through, 0)); err != nil {
		p.failure = fmt.Sprintf("PR #%d: Verify the unique work-unit binding and refresh its prerequisite issues", e.PR)
		return nil, err
	}
	o := domain.AutomationOccurrence{Event: e, Snapshot: req.Admission.Snapshot, Landing: &domain.LandingArtifact{HeadRef: c.Pull.HeadRef, BaseRef: c.Pull.BaseRef, Permission: w.Grant.Permission, DeclaredScope: w.Scope, OwnerOrder: order, Proof: grant}}
	o.Event.Approval = &domain.AutomationLabelEvent{ActorID: e.Approval.ActorID, Head: w.Grant.Head}
	if resume != "" {
		err = r.Store.Read(ctx, func(tx *store.ReadTx) error {
			old, err := tx.AutomationOccurrence(ctx, resume)
			if err != nil {
				return err
			}
			if old.Landing == nil || old.Snapshot != o.Snapshot || !reflect.DeepEqual(old.Event, o.Event) || !slices.Equal(old.Landing.DeclaredScope, w.Scope) || p.snap.selection.GrantEvidence != grant {
				return store.ErrStaleWrite
			}
			o = old
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return &store.LandingProof{Occurrence: o, Request: req, Advice: result.Evidence, GrantEvidence: grant, Proposed: w.Grant.Proposed, Pushes: w.Pushes}, nil
}

func (r *ActiveResourceReconciler) refreshLandingPrerequisites(ctx context.Context, w publish.AutomationWatch, pr int, since time.Time) error {
	var pending []domain.UnmergedPrerequisite
	repo := w.Scope.RepositoryID
	err := r.Store.Read(ctx, func(tx *store.ReadTx) error {
		d, err := tx.LandingDeclaration(ctx, repo, pr)
		if err != nil || d == nil {
			return err
		}
		pending, err = tx.UnmergedPrerequisites(ctx, repo, d.DependsOnIssues, since)
		return err
	})
	if err != nil || len(pending) == 0 {
		return err
	}
	var watches []engine.PrerequisiteWatch
	for _, issue := range pending {
		watches = append(watches, engine.PrerequisiteWatch{Repo: w.Repo, RepositoryID: repo, IssueNumber: issue.IssueNumber, ObservedSince: since})
	}
	return r.observePrerequisites(ctx, prerequisiteRepository{repo: w.Repo, id: repo}, watches)
}

func (r *ActiveResourceReconciler) commitLanding(ctx context.Context, tx *store.InternalTx, p *landingPass, live automationAdmission, proof *store.LandingProof) error {
	s := p.watch.Scope
	current, err := tx.CurrentAutomationControl(ctx, s)
	if err != nil {
		return err
	}
	if !current.Enabled || current.Paused || current.Revision != p.snap.control.Revision || current.Transfer == nil || current.Transfer.Exclusion != live.Transfer || !p.pin.Matches(current) || !r.automation.now().Before(p.live.Expires) {
		return store.ErrStaleWrite
	}
	project, protected, err := r.automation.verify(ctx, &tx.ReadTx, live)
	if err != nil {
		return err
	}
	if project.Repo != p.watch.Repo || strings.TrimPrefix(project.BaseRef, "refs/heads/") != p.inventory.Target.Branch {
		return store.ErrStaleWrite
	}
	pin, err := tx.LastAutomationSnapshot(ctx, s)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(pin, p.latest) || !live.consent.Enrollment.Covers(pin, live.Snapshot) {
		return store.ErrStaleWrite
	}
	if err = tx.CheckAutomationSnapshotRevocations(ctx, pin); err != nil {
		return err
	}
	if err = r.automation.checkPin(ctx, &tx.ReadTx, live, p.pin); err != nil {
		return err
	}
	backlog, err := r.automation.automationBacklog(ctx, &tx.ReadTx, s)
	if err != nil {
		return err
	}
	if len(backlog.unfinished) > 0 && !canRetryLanding(ctx, &tx.ReadTx, p, backlog) {
		p.failure = "Reconcile unfinished landing attempts and confirm their receipts before selecting or resuming"
		if work, err := tx.UnfinishedAutomation(ctx, p.snap.selection.Occurrence); err != nil {
			return err
		} else if slices.ContainsFunc(work, func(w store.AutomationWork) bool { return w.Exhausted }) {
			p.failure = fmt.Sprintf("PR #%d: The landing attempt limit is used up. Correct the last failure, then obtain fresh approval", p.snap.selection.PR)
		}
		return store.ErrStaleWrite
	}
	if proof != nil && proof.Request.Occurrence == "" {
		episode, err := transferEventID(proof.Occurrence.Event)
		if err != nil {
			return err
		}
		if slices.Contains(backlog.started, episode) {
			p.hold(proof.Request.PR, "Obtain fresh approval after release of the previous selection")
			proof = nil
		}
	}
	if proof != nil {
		o := proof.Occurrence
		p.failure = fmt.Sprintf("PR #%d: Revalidate the grant, consent, and policy against current revocations", o.Event.PR)
		w := live.Landing.Grants[o.Event.ID]
		grant, err := r.automation.witnessedGrant(live, w.Grant)
		if err != nil || grant != proof.GrantEvidence {
			return domain.ErrAutomationDenied
		}
		for _, d := range []domain.Digest{w.Grant.Witness, live.Challenge.Payload, p.inventory.Target.Policy} {
			if revoked, err := tx.AutomationRevoked(ctx, d); err != nil || revoked {
				return domain.ErrAutomationDenied
			}
		}
		if !live.coversEvent(o.Event) {
			return domain.ErrAutomationDenied
		}
		if !engine.LandingChangesPermitted(proof.Proposed, protected, o.Landing.DeclaredScope) || !engine.LandingChangesPermitted(proof.Proposed, protected, project.AllowedPaths) {
			p.hold(o.Event.PR, "Remove protected or out-of-scope changes and obtain a fresh approval for the verified tree")
			return p.save(ctx, tx)
		}
		proof.Bounds, proof.Protected, proof.Allowed = live.consent.Enrollment.Bounds, protected, project.AllowedPaths
		id, err := tx.ConfirmLanding(ctx, *proof, time.Unix(p.snap.progress.Through, 0))
		var pending *domain.PrerequisitesUnmergedError
		if errors.As(err, &pending) {
			p.hold(o.Event.PR, fmt.Sprintf("Verify the merge of prerequisite #%d and refresh issue state", pending.Hold.Issues[0].IssueNumber))
			return p.save(ctx, tx)
		}
		if err != nil {
			p.failure = fmt.Sprintf("PR #%d: Recheck the effective binding, declared scope, and approved head or confirmed successor chain", o.Event.PR)
			return err
		}
		p.failure = ""
		p.next.Occurrence, p.next.GrantEvidence, p.next.Advice = id, proof.GrantEvidence, proof.Advice
		p.next.PR, p.next.Event, p.next.ApprovedHead = o.Event.PR, o.Event.ID, o.Event.Approval.Head
		p.next.Head, p.next.Tip, p.next.OwnerOrder = proof.Request.Facts.Head, proof.Request.Tip, o.Landing.OwnerOrder
		proof.Request.Occurrence = id
		proof.Occurrence, err = tx.AutomationOccurrence(ctx, id)
		if err != nil {
			return err
		}
		p.chosen = proof
	}
	return p.save(ctx, tx)
}
