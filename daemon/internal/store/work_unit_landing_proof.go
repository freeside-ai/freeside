package store

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/pathfold"
	"github.com/freeside-ai/freeside/daemon/internal/publicationrecord"
)

func (tx *InternalTx) RecordLandingStep(ctx context.Context, step domain.LandingStep) error {
	return tx.insertAutomation(ctx, `INSERT INTO landing_steps(id,body,attempt)
VALUES(?1,?2,json_extract(?2,'$.attempt')) ON CONFLICT(id) DO NOTHING`, step)
}

func (tx *InternalTx) RecordLandingMerge(ctx context.Context, merge domain.LandingMerge) (domain.Digest, error) {
	if err := merge.Validate(); err != nil {
		return "", err
	}
	first, err := tx.LandingMerge(ctx, merge.Pull.RepositoryID, merge.Pull.PRNumber)
	switch {
	case errors.Is(err, ErrNotFound):
		if err := tx.insertAutomation(ctx, `INSERT INTO landing_merges(id,body) VALUES(?,?)`, merge); err != nil {
			return "", err
		}
		return domain.AutomationDigest(merge)
	case err != nil:
		return "", err
	case merge.Pull.MaterialChangeFrom(first.Pull) || !slices.Equal(merge.Parents, first.Parents) ||
		merge.Tree != first.Tree || merge.Through != first.Through:
		return "", ErrImmutableConflict
	}
	return domain.AutomationDigest(first)
}

func (tx *ReadTx) LandingMerge(ctx context.Context, repositoryID int64, pr int) (domain.LandingMerge, error) {
	return scanAutomation[domain.LandingMerge](tx.tx.QueryRowContext(ctx, `SELECT id,body FROM landing_merges
WHERE json_extract(body,'$.pull.repository_id')=? AND json_extract(body,'$.pull.pr_number')=?`, repositoryID, pr))
}

func (tx *InternalTx) RecordWorkUnitLandingProof(ctx context.Context, p domain.WorkUnitLandingProof) error {
	if err := p.Validate(); err != nil {
		return err
	}
	binding, err := tx.EffectiveWorkUnitPRBinding(ctx, p.UnitID)
	if err != nil {
		return err
	}
	if _, err := tx.checkLanding(ctx, binding, p, nil); err != nil {
		return err
	}
	return tx.insertAutomation(ctx, `INSERT INTO work_unit_landing_proofs(id,body,unit_id,occurrence,merge_id,merge_attempt)
VALUES(?1,?2,json_extract(?2,'$.unit_id'),json_extract(?2,'$.occurrence'),json_extract(?2,'$.merge'),json_extract(?2,'$.merge_attempt'))
ON CONFLICT(id) DO NOTHING`, p)
}

func (tx *ReadTx) WorkUnitBindingForPull(ctx context.Context, unit domain.WorkUnitID, pull domain.PullMergeFact) (domain.WorkUnitPRBinding, bool, error) {
	b, err := tx.EffectiveWorkUnitPRBinding(ctx, unit)
	if err != nil {
		return b, false, err
	}
	return tx.bindingForPull(ctx, b, pull)
}

func LandingCreditRefused(err error) bool {
	return errors.Is(err, domain.ErrAutomationDenied) || IsRowVerdict(err) || errors.Is(err, domain.ErrVerificationFloorRegressed) ||
		errors.Is(err, domain.ErrRequirementSetUntrusted) || errors.Is(err, domain.ErrRequirementDefinitionMismatch)
}

func (tx *ReadTx) bindingForPull(ctx context.Context, b domain.WorkUnitPRBinding, pull domain.PullMergeFact) (domain.WorkUnitPRBinding, bool, error) {
	if !pull.Merged || pull.HeadSHA == b.HeadSHA || pull.BaseRef != b.BaseRef || pull.RepositoryID != b.RepositoryID || pull.PRNumber != b.PRNumber || pull.Repo != b.Repo {
		return b, false, nil
	}
	proofs, err := queryAll(ctx, tx.tx, scanAutomation[domain.WorkUnitLandingProof],
		`SELECT id,body FROM work_unit_landing_proofs WHERE unit_id=?`, b.UnitID)
	if err != nil {
		return b, false, err
	}
	pending := false
	for _, p := range proofs {
		waiting, err := tx.checkLanding(ctx, b, p, &pull)
		if LandingCreditRefused(err) {
			continue
		}
		if err != nil {
			return b, false, err
		}
		if waiting {
			pending = true
			continue
		}
		b.HeadSHA = pull.HeadSHA
		return b, false, nil
	}
	if !pending {
		pending, err = tx.landingCreditAwaited(ctx, b.UnitID, pull, proofs)
	}
	return b, pending, err
}

func (tx *ReadTx) landingCreditAwaited(ctx context.Context, unit domain.WorkUnitID, pull domain.PullMergeFact, proofs []domain.WorkUnitLandingProof) (bool, error) {
	selected, err := tx.LandingSelection(ctx, pull.RepositoryID)
	if err != nil || selected.Occurrence == "" || selected.PR != pull.PRNumber ||
		slices.ContainsFunc(proofs, func(p domain.WorkUnitLandingProof) bool { return p.Occurrence == selected.Occurrence }) {
		return false, err
	}
	control, err := tx.LatestAutomationControl(ctx, pull.RepositoryID, domain.LandApprovedPRs)
	if err != nil || !control.Enabled || control.Paused || control.Designation.Generation != selected.Generation {
		return false, err
	}
	o, err := tx.AutomationOccurrence(ctx, selected.Occurrence)
	if err != nil || o.Landing == nil || o.Landing.Binding == nil || o.Landing.Binding.UnitID != unit {
		return false, err
	}
	history, err := tx.LandingTransitions(ctx, selected.Occurrence)
	if err != nil || len(history) == 0 || history[len(history)-1].Head != pull.HeadSHA ||
		slices.ContainsFunc(history, func(t domain.LandingTransition) bool { return t.HandBack != nil || t.Rework }) {
		return false, err
	}
	progress, err := tx.AutomationProgress(ctx, control.Designation.Scope)
	if err != nil || len(progress.Gaps) > 0 {
		return false, err
	}
	work, err := tx.UnfinishedAutomation(ctx, selected.Occurrence)
	if err != nil || slices.ContainsFunc(work, func(w AutomationWork) bool { return w.Uncertain != nil }) {
		return false, err
	}
	settled, err := tx.LandingSettled(ctx, selected.Occurrence, pull.RepositoryID, pull.PRNumber)
	return !settled, err
}

type landingEpisode struct {
	base       domain.BaseRevision
	occurrence domain.AutomationOccurrence
	controls   []domain.AutomationControl
	snapshot   domain.AutomationSnapshot
	profile    domain.AutomationTrustProfile
	bounds     domain.AutomationBounds
	policy     domain.Digest
	trust      domain.Digest
	protected  []string
	pushes     []domain.AutomationEvent
	pending    bool
	previous   time.Time
	epoch      int64
	fence      int64
}

func (tx *ReadTx) checkLanding(ctx context.Context, b domain.WorkUnitPRBinding, p domain.WorkUnitLandingProof, observed *domain.PullMergeFact) (bool, error) {
	m, err := tx.LandingMerge(ctx, b.RepositoryID, b.PRNumber)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return false, err
	}
	var evidence domain.Digest
	if err == nil {
		evidence, err = domain.AutomationDigest(m)
		if err != nil {
			return false, err
		}
		if b.Repo != m.Pull.Repo || b.BaseRef != m.Pull.BaseRef || (observed != nil && observed.MaterialChangeFrom(m.Pull)) {
			return false, domain.ErrAutomationDenied
		}
	}
	if b.UnitID != p.UnitID || (p.Merge != "" && p.Merge != evidence) {
		return false, domain.ErrAutomationDenied
	}
	episode, err := tx.landingEpisode(ctx, b, p, m.Through)
	if err != nil {
		return false, err
	}
	history, err := tx.LandingTransitions(ctx, p.Occurrence)
	if err != nil {
		return false, err
	}
	if len(history) != len(p.Transitions) || len(episode.pushes) != len(history) {
		return false, domain.ErrAutomationDenied
	}
	head := episode.occurrence.Landing.Binding.HeadSHA
	coversEffective := head == b.HeadSHA
	var tree string
	for n, t := range history {
		id, err := domain.AutomationDigest(t)
		if err != nil {
			return false, err
		}
		if id != p.Transitions[n] || t.Occurrence != p.Occurrence || t.Sequence != int64(n)+1 || t.Predecessor != head || t.HandBack != nil || t.Rework {
			return false, domain.ErrAutomationDenied
		}
		step, err := scanAutomation[domain.LandingStep](tx.tx.QueryRowContext(ctx, `SELECT id,body FROM landing_steps WHERE id=?`, t.TreeChanges))
		if err != nil {
			return false, err
		}
		if err := tx.checkLandingStep(ctx, &episode, t, step, episode.pushes[n]); err != nil {
			return false, err
		}
		head, tree = t.Head, step.Tree
		coversEffective = coversEffective || head == b.HeadSHA
	}
	last := history[len(history)-1]
	if !coversEffective || head == b.HeadSHA || (observed != nil && observed.HeadSHA != head) ||
		(evidence != "" && (head != m.Pull.HeadSHA || m.Parents[0] != last.Tip || m.Tree != tree || m.Pull.ObservedAt.Before(episode.previous))) {
		return false, domain.ErrAutomationDenied
	}
	effect := domain.AutomationEffect{
		Occurrence: p.Occurrence, Action: domain.MergePR, Head: head,
		Merge: &domain.AutomationMerge{BaseRef: episode.occurrence.Landing.BaseRef, Tip: last.Tip},
	}
	if err := tx.checkLandingAttempt(ctx, &episode, effect, p.MergeAttempt, evidence, m.Pull.ObservedAt); err != nil {
		return false, err
	}
	return episode.pending, nil
}

func LandingExclusions(profile domain.AutomationTrustProfile, project []string) []string {
	cfg := profile.ProtectedPaths
	patterns := slices.Concat(importer.DefaultAutomationControlPatterns, importer.DefaultReviewerInstructionPatterns,
		importer.DefaultGitMetadataPatterns, cfg.ExtraAutomationControlPatterns, cfg.ExtraReviewerInstructionPatterns,
		cfg.ExtraGitMetadataPatterns, cfg.ExtraVerificationControlPatterns, cfg.ExtraPromptsAndPolicyPatterns,
		cfg.ExtraEgressAndTrustPatterns, cfg.ExtraMaterialityRulesPatterns, project)
	slices.Sort(patterns)
	return slices.Compact(patterns)
}

func (tx *ReadTx) landingEpisode(ctx context.Context, b domain.WorkUnitPRBinding, p domain.WorkUnitLandingProof, through int64) (landingEpisode, error) {
	var e landingEpisode
	e.base = domain.BaseRevision{Repo: b.Repo, RepositoryID: b.RepositoryID, BaseRef: b.BaseRef}
	o, err := tx.AutomationOccurrence(ctx, p.Occurrence)
	if err != nil {
		return e, err
	}
	e.occurrence = o
	if o.Landing == nil || o.Landing.Binding == nil {
		return e, domain.ErrAutomationDenied
	}
	approved := *o.Landing.Binding
	current := approved
	current.HeadSHA = b.HeadSHA
	if current != b {
		return e, domain.ErrAutomationDenied
	}
	d, err := tx.GetWorkUnitDeclaration(ctx, b.UnitID)
	if err != nil {
		return e, err
	}
	s := o.Event.Scope
	if d.ProjectID != s.Project || !slices.Equal(d.DeclaredPaths, o.Landing.DeclaredScope) {
		return e, domain.ErrAutomationDenied
	}
	item, err := tx.PublishedProductionReadyItemID(ctx, d.RunID)
	if err != nil {
		return e, err
	}
	ready, err := tx.GetReadyItemPRBinding(ctx, item)
	if err != nil {
		return e, err
	}
	entry, err := tx.GetInbox(ctx, publicationrecord.OutcomeKey(ready.PublicationIdentity))
	if err != nil {
		return e, err
	}
	outcome, err := decodeReadyPublicationOutcome(entry.Payload)
	if err != nil {
		return e, err
	}
	if "refs/heads/"+outcome.Branch != o.Landing.HeadRef {
		return e, domain.ErrAutomationDenied
	}
	covers, err := tx.WorkUnitBindingCovers(ctx, b, ready.HeadSHA)
	if err != nil {
		return e, err
	}
	approval, err := domain.LandingApprovalDigest(o.Event, ready, *o.Landing, p.Proposed)
	if err != nil {
		return e, err
	}
	if !covers || (approved.HeadSHA != ready.HeadSHA && approved.HeadSHA != b.HeadSHA) ||
		ready.RunID != d.RunID || ready.Repo != b.Repo || ready.RepositoryID != b.RepositoryID ||
		ready.PRNumber != b.PRNumber || ready.BaseRef != b.BaseRef || approval != o.Landing.Proof ||
		o.Event.At.Before(ready.RecordedAt) {
		return e, domain.ErrAutomationDenied
	}
	policy, err := tx.GetResolvedPolicy(ctx, d.RunID)
	if err != nil {
		return e, err
	}
	e.policy = policy.Digest
	project, err := tx.GetProject(ctx, d.ProjectID)
	if err != nil {
		return e, err
	}
	if project.Repo != b.Repo || project.RepositoryID != b.RepositoryID {
		return e, domain.ErrAutomationDenied
	}
	e.profile, err = tx.LatestTrustProfile(ctx, project.Repo)
	if err != nil {
		return e, err
	}
	if e.profile.RepositoryID != b.RepositoryID {
		return e, domain.ErrAutomationDenied
	}
	if !slices.Equal(p.Exclusions, LandingExclusions(e.profile, p.Exclusions)) {
		return e, domain.ErrAutomationDenied
	}
	e.protected = p.Exclusions
	if !e.permits(p.Proposed) {
		return e, domain.ErrAutomationDenied
	}
	e.trust, err = domain.AutomationDigest(p.Exclusions)
	if err != nil {
		return e, err
	}
	e.controls, err = tx.AutomationControlHistory(ctx, s)
	if err != nil {
		return e, err
	}
	e.snapshot, err = tx.AutomationSnapshot(ctx, o.Snapshot)
	if err != nil {
		return e, err
	}
	currentControl, err := tx.LatestAutomationControl(ctx, s.RepositoryID, s.Role)
	if err != nil {
		return e, err
	}
	if !e.snapshot.Matches(currentControl) || o.Event.Approval.ActorID == e.snapshot.Holder.BotID {
		return e, domain.ErrAutomationDenied
	}
	for _, subject := range []domain.Digest{p.Occurrence, o.Landing.Proof, e.policy, e.trust, e.profile.ProfileDigest} {
		revoked, err := tx.AutomationRevoked(ctx, subject)
		if err != nil {
			return e, err
		}
		if revoked {
			return e, domain.ErrAutomationDenied
		}
	}
	progress, err := tx.AutomationProgress(ctx, s)
	if err != nil {
		return e, err
	}
	events, err := queryAll(ctx, tx.tx, scanAutomation[domain.AutomationEvent],
		`SELECT id,body FROM automation_events WHERE repository=? AND role=? AND pr=? AND position>=?
ORDER BY position,event_id`, s.RepositoryID, s.Role, b.PRNumber, o.Event.Position)
	if err != nil {
		return e, err
	}
	position := o.Event.Position
	for _, event := range events {
		if event.ID == o.Event.ID && event.Scope == s {
			continue
		}
		if event.Scope != s || event.Push == nil || event.Position <= position {
			return e, domain.ErrAutomationDenied
		}
		position = event.Position
		e.pushes = append(e.pushes, event)
	}
	if through == 0 {
		through = position
	}
	if progress.Cutoff >= o.Event.Position || progress.Through < through || through < position {
		return e, domain.ErrAutomationDenied
	}
	for _, gap := range progress.Gaps {
		if gap.First <= through && gap.Last >= o.Event.Position {
			return e, domain.ErrAutomationDenied
		}
	}
	e.previous = o.Event.At
	return e, nil
}

func (e *landingEpisode) permits(changes []domain.LandingTreeChange) bool {
	for _, change := range changes {
		normalized := pathfold.NormalizeAliases(change.Path)
		if !importer.MatchesAllowlist(e.occurrence.Landing.DeclaredScope, change.Path) ||
			pathfold.MatchAny(e.protected, change.Path, false) || pathfold.MatchAny(e.protected, change.Path, true) ||
			(normalized != change.Path && pathfold.MatchAny(e.protected, normalized, true)) {
			return false
		}
	}
	return true
}

func (tx *ReadTx) checkLandingStep(ctx context.Context, e *landingEpisode, t domain.LandingTransition, step domain.LandingStep, event domain.AutomationEvent) error {
	if step.Tip != t.Tip || step.Head != t.Head || t.ActorID != e.snapshot.Holder.BotID || !e.permits(step.Changes) ||
		*event.Push != (domain.AutomationPush{Before: t.Predecessor, After: t.Head, ActorID: t.ActorID}) {
		return domain.ErrAutomationDenied
	}
	push, err := domain.AutomationDigest(event)
	if err != nil {
		return err
	}
	effect := domain.AutomationEffect{
		Occurrence: t.Occurrence, Action: domain.UpdatePRRef, Head: t.Predecessor,
		Update: &domain.AutomationRefUpdate{Ref: e.occurrence.Landing.HeadRef, NewHead: t.Head},
	}
	if err := tx.checkLandingAttempt(ctx, e, effect, step.Attempt, push, event.At); err != nil {
		return err
	}
	return tx.checkLandingReviews(ctx, e, t, step.TipRecipe)
}

func (tx *ReadTx) checkLandingAttempt(ctx context.Context, e *landingEpisode, effect domain.AutomationEffect, attempt, evidence domain.Digest, at time.Time) error {
	key, err := effect.Key()
	if err != nil {
		return err
	}
	attempts, err := tx.AutomationAttempts(ctx, key)
	if err != nil {
		return err
	}
	if len(attempts) == 0 {
		if effect.Action == domain.MergePR && attempt == "" {
			return nil
		}
		return domain.ErrAutomationDenied
	}
	a := attempts[len(attempts)-1]
	i := a.Intent
	id, err := domain.AutomationDigest(i)
	if err != nil {
		return err
	}
	earliest := i.Started
	if effect.Action == domain.UpdatePRRef {
		earliest = earliest.Truncate(time.Second)
	}
	if id != attempt || i.Obligation != key || i.Started.Before(e.previous) || (!at.IsZero() && at.Before(earliest)) ||
		i.ControlRevision > int64(len(e.controls)) || i.Epoch < e.epoch || (i.Epoch == e.epoch && i.Fence < e.fence) {
		return domain.ErrAutomationDenied
	}
	control := e.controls[i.ControlRevision-1]
	if control.Revision != i.ControlRevision || !control.Enabled || control.Paused || !e.snapshot.Matches(control) {
		return domain.ErrAutomationDenied
	}
	payload, err := tx.AutomationPayload(ctx, i.Payload)
	if err != nil {
		return err
	}
	want, err := domain.AutomationDigest(effect)
	if err != nil {
		return err
	}
	if i.Payload != want {
		return domain.ErrAutomationDenied
	}
	grant, err := tx.AutomationGrant(ctx, i.Grant)
	if err != nil {
		return err
	}
	if !e.snapshot.Includes(grant) || grant.Action != effect.Action || grant.Bounds.Policy != e.policy || grant.Bounds.Trust != e.trust ||
		grant.Bounds.Profile != e.profile.ProfileDigest || i.Started.Before(grant.ValidFrom) || !i.Started.Before(grant.ValidUntil) {
		return domain.ErrAutomationDenied
	}
	if err := tx.checkAutomationRevocations(ctx, e.snapshot, i.Grant); err != nil {
		return err
	}
	if e.epoch != 0 && grant.Bounds != e.bounds {
		return domain.ErrAutomationDenied
	}
	e.bounds = grant.Bounds
	e.previous, e.epoch, e.fence = at, i.Epoch, i.Fence
	if a.Receipt == nil {
		e.pending = true
		return nil
	}
	if !a.Receipt.Matches(i, payload) || a.Receipt.Landing == nil || a.Receipt.Landing.Evidence != evidence {
		return domain.ErrAutomationDenied
	}
	return nil
}

func (tx *ReadTx) checkLandingReviews(ctx context.Context, e *landingEpisode, t domain.LandingTransition, tipRecipe domain.Digest) error {
	base := e.base
	base.BaseSHA = t.Tip
	recipes, err := tx.EffectiveApprovedRecipes(ctx, base.RepositoryID)
	if err != nil {
		return err
	}
	if !recipes[tipRecipe] {
		return domain.ErrAutomationDenied
	}
	review, err := domain.LandingReviewRecipe(e.profile, t.Tip)
	if err != nil {
		return err
	}
	policy, err := t.CheckPolicy(e.bounds)
	if err != nil {
		return err
	}
	for _, check := range []struct {
		id     domain.Digest
		class  domain.VerificationCheckClass
		recipe domain.Digest
	}{
		{t.Verification, domain.CheckClassCleanVerification, tipRecipe},
		{t.Review, domain.CheckClassIndependentReview, review},
	} {
		proof, resolution, err := tx.reconstructCheckProof(ctx, check.id)
		if err != nil {
			return err
		}
		if proof.Base == nil || *proof.Base != base || proof.CandidateHead != t.Head || proof.MergeSHA != "" ||
			resolution.CheckClass != check.class || resolution.ResolvedPolicyDigest != policy || !resolution.Applicable ||
			resolution.Kind != domain.RequirementRequired || !resolution.BaseDependent || proof.RecipeDigest != check.recipe {
			return domain.ErrAutomationDenied
		}
	}
	return nil
}
